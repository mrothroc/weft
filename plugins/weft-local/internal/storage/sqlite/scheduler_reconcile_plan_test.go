package sqlite

import (
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Inspect the SQL actually used by the provider, rather than a test-only query.
func TestSchedulerDispatchReconcileIndexedPlans(t *testing.T) {
	s := newTestStore(t)
	source, err := os.ReadFile("scheduler_dispatch_reconcile.go")
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "provider.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	queries := []string{}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(lit.Value)
		if err == nil && strings.HasPrefix(text, "SELECT binding,scheduler_origin FROM dispatch_lifecycle_handles") {
			queries = append(queries, text)
		}
		return true
	})
	if len(queries) == 0 {
		t.Fatal("provider query census empty")
	}
	for _, exact := range []bool{false, true} {
		found := false
		for _, query := range queries {
			legacy := strings.Contains(query, "(?=''")
			isExact := strings.Contains(query, "run_id=?") && !legacy
			if !legacy && isExact != exact {
				continue
			}
			found = true
			run := ""
			if exact {
				run = "target-run"
			}
			args := []any{"namespace", "/repo", "", run, run, run, 101}
			if !legacy {
				if exact {
					args = []any{"namespace", run, "/repo", "", 101}
				} else {
					args = []any{"namespace", "/repo", "", 101}
				}
			}
			rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
			if err != nil {
				t.Fatal(err)
			}
			details := []string{}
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
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(details, "\n")
			t.Logf("exact=%v plan:\n%s", exact, plan)
			want := "dispatch_scheduler_due"
			if exact {
				want = "dispatch_submission_run"
			}
			if !strings.Contains(plan, want) || strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "CORRELATED") || strings.Contains(plan, "SCAN ") {
				t.Errorf("history-dependent reconciliation plan (exact=%v), want indexed %s:\n%s", exact, want, plan)
			}
		}
		if !found {
			t.Errorf("no production query for exact=%v", exact)
		}
	}
	rows, err := s.db.Query("EXPLAIN QUERY PLAN SELECT receipt FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND run_id=? AND effect_kind='scheduler_feedback'", "run")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	plan := ""
	for rows.Next() {
		var a, b, c int
		var d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		plan += d
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "dispatch_receipt_run") || strings.Contains(plan, "SCAN ") {
		t.Fatalf("historical receipt lookup not indexed: %s", plan)
	}
}

func TestSchedulerDispatchDiscoverySchemaGuards(t *testing.T) {
	for _, index := range []string{"dispatch_scheduler_due", "dispatch_submission_run", "dispatch_receipt_run"} {
		t.Run(index, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.db.Exec("DROP INDEX " + index); err != nil {
				t.Fatal(err)
			}
			table := "dispatch_lifecycle_handles"
			if index == "dispatch_receipt_run" {
				table = "dispatch_lifecycle_receipts"
			}
			if _, err := s.db.Exec("CREATE INDEX " + index + " ON " + table + "(authority_kind)"); err != nil {
				t.Fatal(err)
			}
			// Exercise this lane's amended migration guard, rather than the
			// unrelated current-version warm-open path.
			if _, err := s.db.Exec("UPDATE _weft_meta SET value='67' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(s.dbPath, s.projectRoot, false)
			if err == nil {
				if e := reopened.Close(); e != nil {
					t.Error(e)
				}
				t.Fatal("incompatible discovery index was accepted/recreated")
			}
			if !strings.Contains(err.Error(), index) {
				t.Fatalf("wrong refusal: %v", err)
			}
		})
	}
}

func schedulerDiscoverySchemaSnapshot(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query("SELECT name,sql FROM sqlite_master WHERE name LIKE 'dispatch_%' AND sql IS NOT NULL ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		out[name] = normalizedDispatchDDL(ddl)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if len(out) < 10 {
		t.Fatal("empty/narrow discovery schema snapshot")
	}
	return out
}
func assertSchedulerDiscoverySnapshot(t *testing.T, db *sql.DB, want map[string]string) {
	t.Helper()
	got := schedulerDiscoverySchemaSnapshot(t, db)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fresh/upgraded discovery schema differ: got=%v want=%v", got, want)
	}
}

func TestSchedulerDispatchSupportingPlans(t *testing.T) {
	s := newTestStore(t)
	cases := []struct {
		file, prefix, index string
		args                []any
	}{
		{"scheduler_pool_recovery.go", "SELECT q.id,q.task_id", "dispatch_receipt_run", []any{"run"}},
		{"scheduler_dispatch_transfer.go", "SELECT receipt FROM dispatch_lifecycle_receipts", "dispatch_scheduler_source", []any{"task", "acquisition"}},
		{"scheduler_recovery.go", "SELECT binding,handle_token", "dispatch_scheduler_expiry", []any{"2030-01-01T00:00:00.000000000Z"}},
	}
	for _, tc := range cases {
		f, err := parser.ParseFile(token.NewFileSet(), tc.file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		query := ""
		ast.Inspect(f, func(n ast.Node) bool {
			if query != "" {
				return false
			}
			if expr, ok := n.(ast.Expr); ok {
				if text, ok := schedulerSupportingSQL(expr); ok && strings.HasPrefix(text, tc.prefix) {
					query = text
					return false
				}
			}
			return true
		})
		if query == "" {
			t.Fatal("supporting query missing", tc.file)
		}
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		plan := ""
		for rows.Next() {
			var a, b, c int
			var d string
			if err := rows.Scan(&a, &b, &c, &d); err != nil {
				t.Fatal(err)
			}
			plan += d + "\n"
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s plan:\n%s", tc.file, plan)
		if !strings.Contains(plan, tc.index) || strings.Contains(plan, "SCAN ") {
			t.Fatalf("history-dependent supporting lookup: %s", plan)
		}
	}
	rows, err := s.db.Query("EXPLAIN QUERY PLAN SELECT count(*) FROM dispatch_lifecycle_handles WHERE task_id=? AND "+dispatchTaskHeldSQL(""), "task")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	plan := ""
	for rows.Next() {
		var a, b, c int
		var d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		plan += d
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "dispatch_lifecycle_task_owner") || !strings.Contains(plan, "dispatch_execution_task_head") || strings.Contains(plan, "SCAN ") {
		t.Fatalf("current holds scan history: %s", plan)
	}
}

// Expand the same static SQL fragments used by the production lookup before
// running EXPLAIN. An unsupported expression cannot stand in for a query.
func schedulerSupportingSQL(expr ast.Expr) (string, bool) {
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			value, err := strconv.Unquote(n.Value)
			return value, err == nil
		}
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			left, leftOK := schedulerSupportingSQL(n.X)
			right, rightOK := schedulerSupportingSQL(n.Y)
			return left + right, leftOK && rightOK
		}
	case *ast.CallExpr:
		fn, ok := n.Fun.(*ast.Ident)
		if ok && fn.Name == "effectOriginalGenerationSQL" && len(n.Args) == 1 {
			column, ok := schedulerSupportingSQL(n.Args[0])
			return effectOriginalGenerationSQL(column), ok
		}
	}
	return "", false
}
