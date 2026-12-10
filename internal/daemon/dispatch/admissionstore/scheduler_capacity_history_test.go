package admissionstore

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSchedulerCapacityOutstandingPlans(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := capacityRequest(t, filepath.Dir(s.path), "unbound")
	if _, _, err := s.ReserveSchedulerCapacity(t.Context(), p, 1); err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), "scheduler_capacity.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	queries := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING {
			text, e := strconv.Unquote(lit.Value)
			if e == nil && strings.HasPrefix(text, "SELECT ") && strings.Contains(text, "FROM dispatch_scheduler_capacity") && strings.Contains(text, "repo_root=? AND retired_at IS NULL") {
				queries[text] = true
			}
		}
		return true
	})
	if len(queries) != 2 {
		t.Fatalf("incomplete count/discovery query census: %d", len(queries))
	}
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		for query := range queries {
			rows, err := c.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, p.RepoRoot)
			if err != nil {
				return err
			}
			plan := ""
			for rows.Next() {
				var a, b, d int
				var detail string
				if err := rows.Scan(&a, &b, &d, &detail); err != nil {
					return err
				}
				plan += detail + "\n"
			}
			err = errors.Join(rows.Err(), rows.Close())
			if err != nil {
				return err
			}
			t.Logf("%s:\n%s", query, plan)
			if !strings.Contains(plan, "dispatch_scheduler_capacity_outstanding") || strings.Contains(plan, "SCAN ") || strings.Contains(plan, "TEMP B-TREE") {
				t.Errorf("retired capacity history is scanned: %s", plan)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
