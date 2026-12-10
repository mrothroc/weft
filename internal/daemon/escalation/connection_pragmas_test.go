package escalation

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
)

// Both escalation store openers keep their pragmas on a pooled connection
// that database/sql replaces; each was applied once with db.Exec before.

func TestEscalationStoreReplacementConnectionKeepsPragmas(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	want := map[string]int{"busy_timeout": 5000, "foreign_keys": 1}
	sqliteguardtest.RequirePragmas(t, store.db, want)
	sqliteguardtest.ReplacePooledConnection(t, store.db)
	sqliteguardtest.RequirePragmas(t, store.db, want)
}

func TestEscalationMigrationOwnerReplacementConnectionKeepsBusyTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	seed, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = seed.Close()
	var db *sql.DB
	handle, err := openMigrationOwner(context.Background(), path, func(s *Store, p string) sqliteguard.Config {
		db = s.db
		return s.m0Config(p)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	sqliteguardtest.ReplacePooledConnection(t, db)
	sqliteguardtest.RequirePragmas(t, db, map[string]int{"busy_timeout": 5000})
}

// The native migration owner opens the escalation store for M0 maintenance;
// its connections take only a busy handler (or query_only), never
// foreign_keys=ON or anything that creates, writes or switches journal mode.
// This guards the pragma list the way the provider opener's guard does.
func TestMigrationOwnerConnectionPragmasAreConnectionSettingsOnly(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location missing")
	}
	source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(file), "store_open_existing.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var opener *ast.FuncDecl
	for _, decl := range source.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "openMigrationOwner" {
			opener = fn
		}
	}
	if opener == nil {
		t.Fatal("openMigrationOwner not found")
	}
	opens := 0
	ast.Inspect(opener, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "sqliteguard" || selector.Sel.Name != "Open" {
			return true
		}
		opens++
		if len(call.Args) != 3 {
			t.Fatalf("sqliteguard.Open in openMigrationOwner takes %d arguments, want 3", len(call.Args))
		}
		pragmas, ok := call.Args[2].(*ast.CompositeLit)
		if !ok || len(pragmas.Elts) == 0 {
			t.Fatal("openMigrationOwner connection pragmas are not a literal list")
		}
		for _, element := range pragmas.Elts {
			pragma, ok := element.(*ast.BasicLit)
			if !ok || pragma.Kind != token.STRING || !strings.HasPrefix(pragma.Value, `"PRAGMA busy_timeout=`) && !strings.HasPrefix(pragma.Value, `"PRAGMA query_only=`) {
				t.Fatalf("openMigrationOwner pragma is not a connection setting: %v", element)
			}
		}
		return true
	})
	if opens != 1 {
		t.Fatalf("openMigrationOwner opens the store %d times through sqliteguard.Open, want 1", opens)
	}
}
