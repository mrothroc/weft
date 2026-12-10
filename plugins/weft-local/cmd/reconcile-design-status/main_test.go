package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const testDesignContent = `<problem_analysis>Test problem</problem_analysis>
<proposed_solution>Test solution<alternatives_considered>Other choices</alternatives_considered></proposed_solution>
<implementation_plan>Test plan<phases>Implement then verify</phases></implementation_plan>
<technical_decisions>Test decisions</technical_decisions>
<testing_strategy>Test testing</testing_strategy>
<risk_assessment>Test risks</risk_assessment>`

type reconcileFixture struct {
	dbPath   string
	taskID   string
	designID string
	reviewID string
}

func createReconcileFixtureDB(t *testing.T) reconcileFixture {
	t.Helper()
	return createReconcileFixtureDBWithAttestation(t, true)
}

func createReconcileFixtureDBWithAttestation(t *testing.T, withAttestation bool) reconcileFixture {
	t.Helper()

	projectRoot := t.TempDir()
	state := filepath.Join(projectRoot, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(state, "sdlc.db")
	store, err := embeddedstorage.OpenSQLiteStore(dbPath, projectRoot, false)
	if err != nil {
		t.Fatalf("OpenSQLiteStore fixture: %v", err)
	}

	ctx := context.Background()
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Reconcile Fixture"})
	if err != nil {
		_ = store.Close()
		t.Fatalf("CreateProject: %v", err)
	}
	tasks := service.NewTaskService(service.DepsFromFullStore(store))
	task, err := tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "Reconcile design",
		NeedsDesign: true,
	})
	if err != nil {
		_ = store.Close()
		t.Fatalf("CreateTask: %v", err)
	}
	design, err := store.CreateDesign(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: testDesignContent,
		Author:  "author",
	})
	if err != nil {
		_ = store.Close()
		t.Fatalf("CreateDesign: %v", err)
	}
	structural, err := designgate.NewDesignReviewPipeline("local", service.NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(design.Content), TaskID: task.ID, ProjectID: task.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	review, err := service.NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
	if err != nil {
		t.Fatal(err)
	}
	if withAttestation {
		if _, err := service.NewDesignAttestationService(store.(storage.DesignAttestationTransactionStore), tasks).Attest(ctx, service.DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: review.ID, ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: "APPROVED"}); err != nil {
			t.Fatal(err)
		}
	}

	checkpointStore(t, store)
	if err := store.Close(); err != nil {
		t.Fatalf("Close fixture store: %v", err)
	}
	assertNoSQLiteSidecars(t, dbPath)

	return reconcileFixture{
		dbPath:   dbPath,
		taskID:   task.ID,
		designID: design.ID,
		reviewID: review.ID,
	}
}

func checkpointStore(t *testing.T, store any) {
	t.Helper()

	dbStore, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		t.Fatalf("store does not expose DB")
	}
	if _, err := dbStore.DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("wal checkpoint fixture: %v", err)
	}
}

func copyFixtureDB(t *testing.T, fixture reconcileFixture) string {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "weft.db")
	copyFile(t, fixture.dbPath, dbPath)
	assertNoSQLiteSidecars(t, dbPath)
	return dbPath
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()

	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil { // #nosec G703 -- test helper; dst is a t.TempDir() path
		t.Fatalf("WriteFile(%q): %v", dst, err)
	}
}

func hashDBFile(t *testing.T, dbPath string) [32]byte {
	t.Helper()
	assertNoSQLiteSidecars(t, dbPath)

	data, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", dbPath, err)
	}
	return sha256.Sum256(data)
}

func assertNoSQLiteSidecars(t *testing.T, dbPath string) {
	t.Helper()

	for _, suffix := range []string{"-wal", "-shm"} {
		path := dbPath + suffix
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("SQLite sidecar exists: %s", path)
		} else if !os.IsNotExist(err) {
			t.Fatalf("Stat(%q): %v", path, err)
		}
	}
}

func stampSchemaVersion(t *testing.T, dbPath string, version int) {
	t.Helper()

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`, version); err != nil {
		_ = db.Close()
		t.Fatalf("stamping schema_version: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing stamped DB: %v", err)
	}
	assertNoSQLiteSidecars(t, dbPath)
}

func TestDryRunReportsWithoutModifying(t *testing.T) {
	fixture := createReconcileFixtureDB(t)
	dbPath := copyFixtureDB(t, fixture)
	before := hashDBFile(t, dbPath)

	var stdout, stderr bytes.Buffer
	err := run(dbPath, true, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run dry-run: %v\nstderr: %s", err, stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "design_id="+fixture.designID+" task_id="+fixture.taskID+" approval_source=design_review_attestation approval_valid=true") {
		t.Fatalf("stdout missing would-approve line:\n%s", out)
	}
	if !strings.Contains(out, "matched=1 updated=0 skipped=0 dry_run=true") {
		t.Fatalf("stdout missing dry-run summary:\n%s", out)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	after := hashDBFile(t, dbPath)
	if before != after {
		t.Fatalf("DB file hash changed after dry-run: before=%x after=%x", before, after)
	}
	assertNoSQLiteSidecars(t, dbPath)
}

func TestDryRunDetectsSchemaMismatchWithoutMigrating(t *testing.T) {
	fixture := createReconcileFixtureDB(t)
	dbPath := copyFixtureDB(t, fixture)
	stampSchemaVersion(t, dbPath, 30)
	before := hashDBFile(t, dbPath)

	var stdout, stderr bytes.Buffer
	err := run(dbPath, true, &stdout, &stderr)
	if err == nil {
		t.Fatal("run dry-run schema mismatch succeeded, want error")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	want := fmt.Sprintf("schema version mismatch: database is v30, this tool expects v%d; no migration was applied", sqlite.SchemaVersion)
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want mismatch report containing %q", stderr.String(), want)
	}
	after := hashDBFile(t, dbPath)
	if before != after {
		t.Fatalf("DB file hash changed after mismatch dry-run: before=%x after=%x", before, after)
	}
}

func TestApplyReportsAttestationWithoutUpdating(t *testing.T) {
	fixture := createReconcileFixtureDB(t)
	dbPath := copyFixtureDB(t, fixture)
	before := hashDBFile(t, dbPath)

	var stdout, stderr bytes.Buffer
	err := run(dbPath, false, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run apply: %v\nstderr: %s", err, stderr.String())
	}
	if after := hashDBFile(t, dbPath); after != before {
		t.Fatal("report-only compatibility mode wrote database")
	}
	out := stdout.String()
	if !strings.Contains(out, "design_id="+fixture.designID+" task_id="+fixture.taskID+" approval_source=design_review_attestation approval_valid=true") {
		t.Fatalf("stdout missing approved line:\n%s", out)
	}
	if !strings.Contains(out, "matched=1 updated=0 skipped=0 dry_run=false") {
		t.Fatalf("stdout missing apply summary:\n%s", out)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}

	store, err := embeddedstorage.OpenSQLiteStoreReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStoreReadOnly after apply: %v", err)
	}
	defer func() { _ = store.Close() }()
	design, err := store.GetDesign(context.Background(), fixture.designID)
	if err != nil {
		t.Fatalf("GetDesign after apply: %v", err)
	}
	if design.Status != string(model.DesignStatusApproved) {
		t.Fatalf("design status = %q, want %q", design.Status, model.DesignStatusApproved)
	}
}

func TestApplyRefusesSchemaMismatch(t *testing.T) {
	fixture := createReconcileFixtureDB(t)
	dbPath := copyFixtureDB(t, fixture)
	stampSchemaVersion(t, dbPath, 30)
	before := hashDBFile(t, dbPath)

	var stdout, stderr bytes.Buffer
	err := run(dbPath, false, &stdout, &stderr)
	if err == nil {
		t.Fatal("run apply schema mismatch succeeded, want error")
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", stdout.String())
	}
	want := fmt.Sprintf("schema version mismatch: database is v30, this tool expects v%d; no migration was applied", sqlite.SchemaVersion)
	if !strings.Contains(stderr.String(), want) {
		t.Fatalf("stderr = %q, want mismatch report containing %q", stderr.String(), want)
	}
	after := hashDBFile(t, dbPath)
	if before != after {
		t.Fatalf("DB file hash changed after mismatch apply: before=%x after=%x", before, after)
	}
}

func TestApplyRejectsApprovedStructuralReceiptUnderAttestation(t *testing.T) {
	fixture := createReconcileFixtureDB(t)
	db, err := sql.Open("sqlite", fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE review_results SET verdict = ? WHERE id = ?`, "approved", fixture.reviewID); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err = run(fixture.dbPath, false, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "matched=0 updated=0 skipped=0") {
		t.Fatalf("structural receipt approved design: %s", stdout.String())
	}
}

func TestApplyIgnoresUnattestedApprovedStructuralReceipt(t *testing.T) {
	fixture := createReconcileFixtureDBWithAttestation(t, false)
	db, err := sql.Open("sqlite", fixture.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE review_results SET verdict = ? WHERE id = ?`, "approved", fixture.reviewID); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if err = run(fixture.dbPath, false, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	out := stdout.String()
	if !strings.Contains(out, "approval_source=structural approval_valid=false") {
		t.Fatalf("unattested structural receipt resolved as approval or wrong source: %s", out)
	}
	if !strings.Contains(out, "matched=0 updated=0 skipped=0") {
		t.Fatalf("unattested structural receipt counted as approval: %s", out)
	}

	store, err := embeddedstorage.OpenSQLiteStoreReadOnly(fixture.dbPath)
	if err != nil {
		t.Fatalf("OpenSQLiteStoreReadOnly: %v", err)
	}
	defer func() { _ = store.Close() }()
	reader, ok := store.(reconcileStore)
	if !ok {
		t.Fatal("read-only store does not provide required approval readers")
	}
	approval, err := designapproval.ResolveCurrent(context.Background(), designapproval.Ports{Designs: reader, Reviews: reader, Attestations: reader, Grandfathers: reader}, fixture.taskID)
	if err != nil {
		t.Fatalf("ResolveCurrent: %v", err)
	}
	if approval.ApprovalValid || approval.ApprovalSource != "structural" || approval.Attestation != nil || approval.LegacyGrandfather != nil {
		t.Fatalf("unattested structural receipt resolved as approval: %+v", approval)
	}
}

func TestReconcileStoreDeclaresApprovalReaders(t *testing.T) {
	contract := reflect.TypeOf((*reconcileStore)(nil)).Elem()
	for _, port := range []reflect.Type{
		reflect.TypeOf((*storage.DesignStore)(nil)).Elem(),
		reflect.TypeOf((*storage.ReviewResultStore)(nil)).Elem(),
		reflect.TypeOf((*storage.DesignAttestationReader)(nil)).Elem(),
		reflect.TypeOf((*storage.DesignApprovalGrandfatherReader)(nil)).Elem(),
	} {
		if !contract.Implements(port) {
			t.Errorf("reconcileStore must declare %s", port.Name())
		}
	}
}
