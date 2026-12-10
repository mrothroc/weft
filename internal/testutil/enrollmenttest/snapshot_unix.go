//go:build unix

package enrollmenttest

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// Compare committed SQL state, including schema and every typed row. Physical
// bytes and WAL layout may change when a contended writable attachment closes.
func LogicalSnapshot(t *testing.T, path string) []string {
	t.Helper()
	db, e := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close enrollment journal: %v", err)
		}
	}()
	tx, e := db.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if err := tx.Rollback(); err != nil {
			t.Errorf("rollback enrollment snapshot: %v", err)
		}
	}()
	rows, e := tx.Query("SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name")
	if e != nil {
		t.Fatal(e)
	}
	var snapshot, tables []string
	for rows.Next() {
		var kind, name, table string
		var definition sql.NullString
		if e = rows.Scan(&kind, &name, &table, &definition); e != nil {
			t.Fatal(e)
		}
		snapshot = append(snapshot, fmt.Sprintf("schema:%q:%q:%q:%q", kind, name, table, definition.String))
		if kind == "table" {
			tables = append(tables, name)
		}
	}
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
	_ = rows.Close()
	for _, table := range tables {
		q := "SELECT * FROM \"" + strings.ReplaceAll(table, "\"", "\"\"") + "\""
		r, e := tx.Query(q)
		if e != nil {
			t.Fatal(e)
		}
		cols, e := r.Columns()
		if e != nil {
			t.Fatal(e)
		}
		snapshot = append(snapshot, fmt.Sprintf("columns:%s:%q", table, cols))
		var contents []string
		for r.Next() {
			values := make([]any, len(cols))
			ptr := make([]any, len(cols))
			for i := range values {
				ptr[i] = &values[i]
			}
			if e = r.Scan(ptr...); e != nil {
				t.Fatal(e)
			}
			typed := make([]string, len(values))
			for i, v := range values {
				typed[i] = fmt.Sprintf("%T:%#v", v, v)
			}
			encoded, e := json.Marshal(typed)
			if e != nil {
				t.Fatal(e)
			}
			contents = append(contents, fmt.Sprintf("%T:%s", values, encoded))
		}
		if e = r.Err(); e != nil {
			t.Fatal(e)
		}
		_ = r.Close()
		sort.Strings(contents)
		for _, v := range contents {
			snapshot = append(snapshot, table+":"+v)
		}
	}
	return snapshot
}

func ConcurrentResults(t *testing.T, a, b *BarrierChild, ae, be error) {
	t.Helper()
	results := []ConcurrentResult{{Out: a.Out.Bytes(), Diag: a.Diag.Bytes(), Cause: a.Cause(), Err: ae}, {Out: b.Out.Bytes(), Diag: b.Diag.Bytes(), Cause: b.Cause(), Err: be}}
	if _, Err := CheckConcurrentOutcome(results); Err != nil {
		t.Fatalf("concurrent enrollment violates AC 5: %v; results=%+v; first cause=%s; second cause=%s", Err, results, a.Cause(), b.Cause())
	}
}
