package runstate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/escalation"
)

func testContext() executor.RunStateContext {
	r := executor.RunBinding{RunID: "run-a", Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "private-token", Generation: "1"}}
	return executor.RunStateContext{ScopeID: "scope", Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "item"}, AuthorRef: "author", Workflow: executor.RunStateWorkflow{Name: "opaque", Version: "1", SHA256: "digest"}, ExecutionID: "execution", Run: r}
}
func testAuthority(ctx context.Context, _ executor.RunStateOperation, commit executor.RunStateCommit) error {
	return commit(ctx, func(context.Context) error { return nil })
}
func testWriter(t *testing.T, s *Store, c executor.RunStateContext) *Writer {
	t.Helper()
	w, err := NewWriter(s, c, executor.MutationAuthorityFunc(testAuthority), nil)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
func apply(t *testing.T, w *Writer, rev uint64, m executor.RunStateMutation) executor.RunStateReceipt {
	t.Helper()
	c, _ := w.ExecutionContext(t.Context())
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID, TaskID: c.Subject.TaskRef})
	r, err := w.Apply(ctx, rev, m)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func TestRunStateColdReadCreatesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "absent")
	s := New(filepath.Join(root, "daemon.db"))
	w := testWriter(t, s, testContext())
	if _, err := w.Load(t.Context(), "run-a"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := w.Lookup(t.Context(), executor.ScopeTask{ScopeID: "scope", Subject: testContext().Subject}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cold read created directory", err)
	}
}

// A daemon.db that other bounded contexts already created (the dispatch
// journal) but that holds no run-state schema has no record either. A cold read
// reports not-found and creates no run-state tables; the first guarded Apply
// initializes.
func TestRunStateColdReadOfSharedDatabaseCreatesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`CREATE TABLE dispatch_admissions(operation_key TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	w := testWriter(t, New(path), testContext())
	if _, err := w.Load(t.Context(), "run-a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("load of a database without run state: %v", err)
	}
	if _, err := w.Lookup(t.Context(), executor.ScopeTask{ScopeID: "scope", Subject: testContext().Subject}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("lookup of a database without run state: %v", err)
	}
	var tables int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('run_states','_run_state_meta')`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("cold read created run-state schema: tables=%d err=%v", tables, err)
	}
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	if state, err := w.Load(t.Context(), "run-a"); err != nil || state.Revision != 1 {
		t.Fatalf("first apply did not initialize: %+v %v", state, err)
	}
}
func TestRunStateAffinitySurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	w := testWriter(t, New(path), testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "engine", SessionID: "native-a"}})
	apply(t, w, 3, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Digest: "sha", Reference: "retained"}})
	reopened := testWriter(t, New(path), testContext())
	state, err := reopened.Load(t.Context(), "run-a")
	if err != nil {
		t.Fatal(err)
	}
	if state.AffinitySessions["alpha"].SessionID != "native-a" || state.Revision != 4 || state.StageVisits[0].Status != "complete" {
		t.Fatalf("lost durable session: %+v", state)
	}
	if _, err := reopened.Load(t.Context(), "other"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	other := testContext()
	other.Subject.TaskRef = "foreign"
	if _, err := testWriter(t, New(path), other).Load(t.Context(), "run-a"); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
		t.Fatal("foreign task read", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		t.Fatal("no database")
	}
}
func TestRunStateSchemaUpgradePreservesDaemonTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	historical, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = historical.Close() }()
	retained, err := historical.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "item", Question: "retained question", Options: []string{"continue"}, Metadata: map[string]string{"fixture": "retained"}})
	if err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`CREATE TABLE sentinel(value TEXT); INSERT INTO sentinel VALUES('retained')`); err != nil {
		t.Fatal(err)
	}
	s := New(path)
	if err = s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err = db.QueryRow(`SELECT value FROM sentinel`).Scan(&got); err != nil || got != "retained" {
		t.Fatal(got, err)
	}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"_run_state_meta", "run_states", "sentinel"}, escalation.PhysicalTableNames()...)
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		t.Fatal(names)
	}
	var id string
	if err = db.QueryRow(`SELECT value FROM _run_state_meta WHERE key='store_id'`).Scan(&id); err != nil || id == "" {
		t.Fatal(id, err)
	}
	if err = s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	var again string
	if err = db.QueryRow(`SELECT value FROM _run_state_meta WHERE key='store_id'`).Scan(&again); err != nil || again != id {
		t.Fatal(again, err)
	}
	reopened, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	var marker string
	if err = db.QueryRow("SELECT value FROM " + escalation.MetadataTableName + " WHERE key='timestamps_normalized'").Scan(&marker); err != nil || marker != "1" {
		t.Fatal("historical migration marker changed", marker, err)
	}
	preserved, err := reopened.GetEscalation(t.Context(), retained.ID)
	if err != nil || !reflect.DeepEqual(preserved, retained) {
		t.Fatalf("historical payload changed: got=%+v want=%+v error=%v", preserved, retained, err)
	}

}
func TestRunStateConcurrentOpen(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.Initialize(t.Context()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}
func TestRunStateUnknownSchemaRefused(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`UPDATE _run_state_meta SET value='99' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = s.Initialize(t.Context()); err == nil {
		t.Fatal("unknown schema accepted")
	}
}
func TestRunStateSessionArtifactsRetained(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	w := testWriter(t, s, testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "complete_visit", Visit: 1, Output: executor.RunStateArtifact{Digest: "digest", Reference: "outside-workspace"}})
	state, err := testWriter(t, New(s.path), testContext()).Load(t.Context(), "run-a")
	if err != nil || state.StageVisits[0].Output.Reference != "outside-workspace" {
		t.Fatal(state, err)
	}
}

func TestRunStateCorruptRowsRefused(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	w := testWriter(t, s, testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, value := range []string{`{}`, `not-json`, `{"schema_version":99}`} {
		if _, err = db.Exec(`UPDATE run_states SET state_json=?`, value); err != nil {
			t.Fatal(err)
		}
		if _, err = w.Load(t.Context(), "run-a"); err == nil {
			t.Fatal("corrupt row accepted", value)
		}
	}
}
func TestRunStateSubjectBinding(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	w := testWriter(t, s, testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	for _, change := range []func(*executor.RunStateContext){func(c *executor.RunStateContext) { c.ScopeID = "foreign" }, func(c *executor.RunStateContext) { c.Subject.Owner = "foreign" }, func(c *executor.RunStateContext) { c.Subject.Store = "foreign" }, func(c *executor.RunStateContext) { c.Subject.TaskRef = "foreign" }, func(c *executor.RunStateContext) { c.AuthorRef = "foreign" }, func(c *executor.RunStateContext) { c.Workflow.SHA256 = "foreign" }} {
		c := testContext()
		change(&c)
		other := testWriter(t, s, c)
		if _, err := other.Load(t.Context(), "run-a"); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
			t.Fatal(err)
		}
		ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
		if _, err := other.Apply(ctx, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"}); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
			t.Fatal(err)
		}
	}
}

func TestRunStateSQLiteURIUsesSharedEncoding(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"C:/workspace/.weft/daemon.db", "file:///C:/workspace/.weft/daemon.db?mode=rw"},
		{"/workspace/project #1/.weft/daemon.db", "file:///workspace/project%20%231/.weft/daemon.db?mode=rw"},
		{"//server/share/.weft/daemon.db", "file:////server/share/.weft/daemon.db?mode=rw"},
	} {
		store := New(filepath.FromSlash(tc.path))
		if got := store.connectionURI("rw"); got != tc.want {
			t.Errorf("URI for %q = %q; want %q", tc.path, got, tc.want)
		}
	}
}
