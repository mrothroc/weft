package adhoclease

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type issuerDrainQueryRecorder struct {
	db    *sql.DB
	query string
	args  []any
}

func (r *issuerDrainQueryRecorder) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	r.query = query
	r.args = append([]any{}, args...)
	return r.db.QueryRowContext(ctx, query, args...)
}
func migratedIssuerDrainDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	adhoclegacy.CreateJournal(t, path)
	layout, err := runtimepath.Resolve(filepath.Join(t.TempDir(), "runtime"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnrollIssuer(t.Context(), Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}, false); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	var version string
	if err := db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil || version != IssuerSchemaVersion {
		t.Fatal("real issuer migration did not complete", version, err)
	}
	return db
}
func issuerDrainPlanDetails(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return details
}
func TestIssuerDrainEpochPlanMatchesPrevious(t *testing.T) {
	db := migratedIssuerDrainDB(t)
	recorded := &issuerDrainQueryRecorder{db: db}
	const epoch = "selected-epoch"
	if _, _, _, err := issuerDrainCounts(t.Context(), recorded, epoch, false); err != nil {
		t.Fatal(err)
	}
	// Frozen previous rotation query: compare against the summed predicate,
	// independently of the production template and current planner output.
	const previous = `SELECT
 (SELECT count(*) FROM adhoc_grant_epochs x JOIN adhoc_grants g USING(lease_token) WHERE x.epoch=? AND g.state NOT IN ('terminal','revoked','declined'))+
 (SELECT count(*) FROM adhoc_binding_epochs x JOIN adhoc_task_bindings b USING(binding_id) WHERE x.epoch=? AND (b.phase<>'closed' OR x.guard_absent<>1))+
 (SELECT count(*) FROM adhoc_issued_references WHERE epoch=? AND outcome IS NULL)`
	actual := issuerDrainPlanDetails(t, db, recorded.query, recorded.args...)
	baseline := issuerDrainPlanDetails(t, db, previous, epoch, epoch, epoch)
	if !slices.Equal(actual, baseline) {
		t.Fatalf("rotation plan differs from previous predicate\nactual:\n%s\nprevious:\n%s", strings.Join(actual, "\n"), strings.Join(baseline, "\n"))
	}
}
func TestIssuerDrainEpochCountParity(t *testing.T) {
	db := migratedIssuerDrainDB(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, epoch := range []string{"epoch-a", "epoch-b", "epoch-c"} {
		exec("UPDATE adhoc_issuer_epochs SET current=0")
		exec("INSERT INTO adhoc_issuer_epochs VALUES(?,?,1,0,0)", epoch, "key-"+epoch)
		for i := range 3 {
			id := fmt.Sprintf("%s-%d", epoch, i)
			exec(`INSERT INTO dispatch_admissions(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,placement,frozen_request,session_ref) VALUES('fixture',?,'enqueue','digest',?,?,'adhoc',X'7b7d','session')`, id, id, id)
			exec("INSERT INTO adhoc_run_epochs(run_id) VALUES(?)", id)
			state, phase, absent := "revoked", "closed", 1
			if i == 0 {
				state, phase, absent = "active", "active", 0
			}
			if i == 2 {
				absent = 0
			}
			exec(`INSERT INTO adhoc_grants(lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,state,granted_at,expires_at,ttl_ns,cadence_ns,issuer_epoch) VALUES(?,'legacy-authority',?,1,1,'owner','source',?,'stamp','stamp',1,1,?)`, id, id, state, epoch)
			exec(`INSERT INTO adhoc_task_bindings(binding_id,lease_token,plugin_owner,plugin_store_id,task_ref,actor_id,phase) VALUES(?,?,'owner','store',?,'actor',?)`, id, id, id, phase)
			exec("UPDATE adhoc_binding_epochs SET guard_absent=? WHERE binding_id=?", absent, id)
			var outcome, kind any
			if i != 0 {
				outcome, kind = []byte(`{}`), "confirmed"
			}
			exec(`INSERT INTO adhoc_issued_references(reference_id,operation_id,lease_token,binding_id,epoch,request,outcome,outcome_kind) VALUES(?,?,?,?,?,X'7b7d',?,?)`, id, id, id, id, epoch, outcome, kind)
		}
	}
	// This is the previous native rotation predicate, before count extraction.
	previous := `SELECT
 (SELECT count(*) FROM adhoc_grant_epochs x JOIN adhoc_grants g USING(lease_token) WHERE x.epoch=? AND g.state NOT IN ` + GrantReleasedStatesSQL() + `),
 (SELECT count(*) FROM adhoc_binding_epochs x JOIN adhoc_task_bindings b USING(binding_id) WHERE x.epoch=? AND (b.phase<>'closed' OR x.guard_absent<>1)),
 (SELECT count(*) FROM adhoc_issued_references WHERE epoch=? AND outcome IS NULL)`
	total := [3]int{}
	for _, epoch := range []string{"epoch-a", "epoch-b", "epoch-c", "missing", ""} {
		var want [3]int
		if err := db.QueryRowContext(t.Context(), previous, epoch, epoch, epoch).Scan(&want[0], &want[1], &want[2]); err != nil {
			t.Fatal(err)
		}
		g, b, r, err := issuerDrainCounts(t.Context(), db, epoch, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := ([3]int{g, b, r}); got != want {
			t.Fatalf("%q: got %v, previous predicate %v", epoch, got, want)
		}
		for i := range total {
			total[i] += want[i]
		}
	}
	if total != ([3]int{3, 6, 3}) {
		t.Fatal("fixture did not retain the intended epochs", total)
	}
	for _, ignored := range []string{"epoch-a", "missing", ""} {
		g, b, r, err := issuerDrainCounts(t.Context(), db, ignored, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := ([3]int{g, b, r}); got != total {
			t.Fatal("all-epoch counts omitted retained data", got, total)
		}
	}
}
