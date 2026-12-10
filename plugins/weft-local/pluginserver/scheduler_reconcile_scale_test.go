package pluginserver

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Seed index/history pressure with named columns from the live schema. The
// retained completed metadata is never an outstanding journal run.
func schedulerRetainedHistory(t *testing.T, db *sql.DB, table, run string, count int) {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var def any
		if err := rows.Scan(&cid, &name, &kind, &notnull, &def, &pk); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	columns, values := []string{}, []string{}
	key := "'history-'||printf('%06d',n)"
	for _, name := range names {
		columns = append(columns, `"`+name+`"`)
		value := "h." + name
		switch name {
		case "operation_key", "run_id", "subject_id":
			value = key
		case "handle_token", "effect_id":
			value = "'" + name + "-'||" + key
		case "binding":
			value = "json_set(CAST(h.binding AS TEXT),'$.run_id'," + key + ",'$.admission_key'," + key + ",'$.provider_admission_key'," + key + ")"
		case "scheduler_origin":
			value = "json_set(CAST(h.scheduler_origin AS TEXT),'$.binding.run_id'," + key + ",'$.binding.admission_key'," + key + ",'$.binding.provider_admission_key'," + key + ")"
		case "receipt":
			value = "json_set(CAST(h.receipt AS TEXT),'$.binding.run_id'," + key + ",'$.binding.admission_key'," + key + ",'$.binding.provider_admission_key'," + key + ")"
		}
		values = append(values, value)
	}
	filter := "h.authority_kind='submission' AND h.run_id=?"
	if table == "dispatch_lifecycle_receipts" {
		filter += " AND h.effect_kind='scheduler_feedback'"
	}
	query := fmt.Sprintf("WITH RECURSIVE history(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM history WHERE n<%d) INSERT INTO %s(%s) SELECT %s FROM %s h,history WHERE %s", count, table, strings.Join(columns, ","), strings.Join(values, ","), table, filter)
	result, err := db.Exec(query, run)
	if err != nil {
		t.Fatal(err)
	}
	n, err := result.RowsAffected()
	if err != nil || n != int64(count) {
		t.Fatalf("history seeding: %d %v", n, err)
	}
}

func TestSchedulerProducer_SettledHistoryScale(t *testing.T) {
	f := newRedispatchFixture(t)
	f.createTask(t, "history template")
	h := newSchedulerHostFixture(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := schedulerReviewComplete(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	const history = 12000
	schedulerRetainedHistory(t, f.store.DB(), "dispatch_lifecycle_handles", first.Run.RunID, history)
	schedulerRetainedHistory(t, f.store.DB(), "dispatch_lifecycle_receipts", first.Run.RunID, history)
	// The obsolete query's failure witness is its history-dependent plan,
	// never how long a particular machine takes to execute it.
	contract, err := h.backend(t).SchedulerDispatchContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+`SELECT binding,scheduler_origin FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND provider_namespace=? AND json_extract(binding,'$.repo_root')=? AND scheduler_origin IS NOT NULL AND run_id>? AND (?='' OR run_id=?) AND (?<>'' OR (phase<>'rejected' AND NOT EXISTS (SELECT 1 FROM dispatch_lifecycle_receipts r WHERE r.authority_kind='submission' AND r.run_id=dispatch_lifecycle_handles.run_id AND r.effect_kind IN ('scheduler_feedback','scheduler_cancel')))) ORDER BY run_id LIMIT ?`, contract.ProviderNamespace, h.root, "", "", "", "", 101)
	if err != nil {
		t.Fatal(err)
	}
	plan := ""
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("obsolete discovery plan (diagnostic, no speed assertion):\n%s", plan)
	if plan == "" || !strings.Contains(plan, "dispatch_lifecycle_handles") || strings.Contains(plan, "dispatch_scheduler_due") {
		t.Fatalf("obsolete-plan control did not expose the history-dependent access path: %s", plan)
	}
	f.createTask(t, "terminal slot after history")
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatalf("history prevents admission: %v", err)
	}
	terminal := schedulerReviewComplete(t, f)
	next := f.createTask(t, "new work after scale recovery")
	start := time.Now()
	passContext, cancelPass := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelPass()
	if err := h.producer(t).Pass(passContext); err != nil {
		t.Fatalf("history prevents terminal retirement: %v", err)
	}
	t.Logf("indexed production pass: history=%d elapsed=%s", history, time.Since(start))
	var n int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending' AND run_id<>?", next, terminal.Run.RunID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("terminal quota was not reused: %d %v", n, err)
	}
}
