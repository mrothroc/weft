//go:build unix

package processtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

func testEnrollmentWALNilChanges(t *testing.T) {
	t.Run("first_writer_repro", func(t *testing.T) {
		// The B008 dispatcher supplies nil. Confirm the pre-compile failure that
		// R25's cleanup masked, without executing a compiler or changing its witness.
		defer func() {
			got := recover()
			if got == nil || !strings.Contains(fmt.Sprint(got), "assignment to entry in nil map") {
				t.Fatalf("wal_nil_refused: first writer reproduction: %v", got)
			}
			t.Log("confirmed first writer panics on nil before any compile receipt")
		}()
		enrollmenttest.FailureTraceOverlay(t, nil)
	})
	t.Run("initialize_before_writers", func(t *testing.T) {
		raw, err := os.ReadFile(cliartifact.RepositoryPath("internal/testutil/enrollmenttest/wal_overlay_unix.go"))
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(token.NewFileSet(), "wal_overlay_unix.go", raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "buildWALOverlay" {
				continue
			}
			if len(fn.Body.List) < 3 {
				t.Fatal("wal_nil_refused: missing builder prefix")
			}
			// Pin the owned local normalization before every existing preparatory writer.
			guard, ok := fn.Body.List[1].(*ast.IfStmt)
			if !ok || guard.Init != nil || guard.Else != nil || len(guard.Body.List) != 1 {
				t.Fatal("wal_nil_refused: missing initialization before writers")
			}
			cond, ok := guard.Cond.(*ast.BinaryExpr)
			if !ok || cond.Op != token.EQL || fmt.Sprint(cond.X) != "changes" || fmt.Sprint(cond.Y) != "nil" {
				t.Fatal("wal_nil_refused: wrong nil condition")
			}
			assign, ok := guard.Body.List[0].(*ast.AssignStmt)
			if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || fmt.Sprint(assign.Lhs[0]) != "changes" {
				t.Fatal("wal_nil_refused: wrong map assignment")
			}
			lit, ok := assign.Rhs[0].(*ast.CompositeLit)
			if !ok || len(lit.Elts) != 0 {
				t.Fatal("wal_nil_refused: not an empty local map")
			}
			mt, ok := lit.Type.(*ast.MapType)
			if !ok || fmt.Sprint(mt.Key) != "string" {
				t.Fatal("wal_nil_refused: wrong map type")
			}
			slice, ok := mt.Value.(*ast.ArrayType)
			if !ok || slice.Len != nil || fmt.Sprint(slice.Elt) != "byte" {
				t.Fatal("wal_nil_refused: wrong map value")
			}
			return
		}
		t.Fatal("wal_nil_refused: missing actual buildWALOverlay")
	})
}
