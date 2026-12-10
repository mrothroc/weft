package pluginserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestPruneTimerProductionWiring(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var defaults, calls int
	pruneCallers := map[string]int{"registrationAdvisory": 0, "runPeriodicWorktreePrune": 0}
	layoutCallers := map[string]int{"pruneRegisteredWorkspaces": 0, "pruneWorkerWorkspaces": 0}
	storeCalls := map[string]int{"PruneWorktree": 0, "PruneWorktreeWithDecisionRecovery": 0}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var sqliteName string
		for _, imported := range file.Imports {
			importPath, _ := strconv.Unquote(imported.Path.Value)
			if importPath == "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite" {
				sqliteName = "sqlite"
				if imported.Name != nil {
					sqliteName = imported.Name.Name
				}
			}
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			caller := ""
			if fn != nil {
				caller = fn.Name.Name
			}
			constructor := name == "bridge_daemon_worker.go" && fn != nil && fn.Name.Name == "newDaemonWorkerBackend" && fn.Recv == nil
			owner := name == "bridge_daemon_worker_workspaces.go" && fn != nil && fn.Name.Name == "pruneRegisteredWorkspaces" && fn.Recv != nil
			allowed := make(map[*ast.SelectorExpr]bool)
			ast.Inspect(decl, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.KeyValueExpr:
					if !pruneTimerIdent(n.Key, "pruneTimeout") {
						break
					}
					value, ok := n.Value.(*ast.SelectorExpr)
					if !constructor || !ok || !pruneTimerIdent(value.X, "context") || value.Sel.Name != "WithTimeout" {
						t.Errorf("%s: prune timer must be assigned only to context.WithTimeout in the constructor", fset.Position(n.Pos()))
						break
					}
					defaults++
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if owner && ok && pruneTimerIdent(sel.X, "b") && sel.Sel.Name == "pruneTimeout" &&
						len(n.Args) == 2 && pruneTimerIdent(n.Args[0], "ctx") && pruneTimerIdent(n.Args[1], "worktreePruneBudget") {
						allowed[sel] = true
					}
					if ok && sel.Sel.Name == "pruneRegisteredWorkspaces" {
						countPruneCall(t, fset, n, pruneCallers, caller)
					}
					if pruneTimerIdent(n.Fun, "pruneWorkerWorkspacesWithLayout") {
						countPruneCall(t, fset, n, layoutCallers, caller)
					}
					if pruneTimerIdent(n.Fun, "pruneWorkerWorkspaces") {
						t.Errorf("%s: production calls the explicit-root prune test seam", fset.Position(n.Pos()))
					}
				case *ast.SelectorExpr:
					if _, guarded := storeCalls[n.Sel.Name]; guarded && pruneTimerIdent(n.X, sqliteName) {
						if caller != "pruneWorkerWorkspacesWithLayout" {
							t.Errorf("%s: %s bypasses the shared worktree sweep", fset.Position(n.Pos()), n.Sel.Name)
						}
						storeCalls[n.Sel.Name]++
					}
					if n.Sel.Name != "pruneTimeout" {
						break
					}
					if !allowed[n] {
						t.Errorf("%s: prune timer referenced outside the shared prune budget arm", fset.Position(n.Pos()))
						break
					}
					calls++
				}
				return true
			})
		}
	}
	if defaults != 1 || calls != 1 {
		t.Errorf("prune timer: got %d constructor defaults and %d budget arms, want one of each", defaults, calls)
	}
	for _, counts := range []map[string]int{pruneCallers, layoutCallers, storeCalls} {
		for name, count := range counts {
			if count != 1 {
				t.Errorf("production prune wiring: %s has %d guarded calls, want one", name, count)
			}
		}
	}
}

func countPruneCall(t *testing.T, fset *token.FileSet, call *ast.CallExpr, callers map[string]int, caller string) {
	t.Helper()
	if _, ok := callers[caller]; !ok {
		t.Errorf("%s: %s bypasses the shared registered worktree prune", fset.Position(call.Pos()), caller)
		return
	}
	callers[caller]++
}

func pruneTimerIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}
