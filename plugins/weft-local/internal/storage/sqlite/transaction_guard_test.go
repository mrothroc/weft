package sqlite

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// frozenReleasedTransactions are released migration sites whose source is
// pinned by TestReleasedMigrationsThroughV69Unchanged, keyed by file and
// function. Released migration code is frozen; a failed COMMIT during migration
// aborts store open, so no pooled connection outlives it.
var frozenReleasedTransactions = map[[2]string]string{
	{"schema_migrations.go", "migrateSchema"}:                      "released migration runner; frozen by the released-migration pin",
	{"schema_migrations_v63_v64.go", "verifyAdhocReferenceSchema"}: "released v63-v64 schema verification; frozen by the released-migration pin",
	{"schema_migrations_v66_v67.go", "verifyDecisionClaimSchema"}:  "released v66-v67 schema verification; frozen by the released-migration pin",
}

func TestStoreTransactionsUseDiscardHelper(t *testing.T) {
	fset := token.NewFileSet()
	frozenSeen := map[[2]string]bool{}
	for _, directory := range []string{".", "sqlitetest"} {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(directory, name)
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				// Scope the exception to the helper, including when scanning sqlite.go.
				fn, isFunc := decl.(*ast.FuncDecl)
				if isFunc && path == "sqlite.go" && fn.Recv == nil && fn.Name.Name == "BeginConnTx" {
					continue
				}
				if isFunc {
					if _, frozen := frozenReleasedTransactions[[2]string{path, fn.Name.Name}]; frozen {
						frozenSeen[[2]string{path, fn.Name.Name}] = true
						continue
					}
				}
				for node := range ast.Preorder(decl) {
					switch node := node.(type) {
					case *ast.SelectorExpr:
						if node.Sel.Name == "BeginTx" {
							t.Errorf("%s: use beginStoreTx or BeginConnTx for a SQLite transaction", fset.Position(node.Pos()))
						}
					case *ast.CallExpr:
						method, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr)
						if !ok || method.Sel.Name != "Begin" {
							continue
						}
						// This method starts a typed maintenance session, with
						// a plan argument. database/sql's Begin takes no arguments.
						if path != "decision_migration.go" || !isFunc || fn.Name.Name != "BeginDecisionMigration" || len(node.Args) != 2 {
							t.Errorf("%s: use beginStoreTx for a SQLite transaction", fset.Position(node.Pos()))
						}
					}
				}
			}
		}
	}
	// A stale allowlist entry must not silently exempt a renamed or new site.
	for site := range frozenReleasedTransactions {
		if !frozenSeen[site] {
			t.Errorf("frozen released transaction site %s:%s no longer exists; remove it from the allowlist", site[0], site[1])
		}
	}
}
