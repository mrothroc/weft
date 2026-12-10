package sqlite

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// optimisticTxSites lists every place outside the store that opens a
// snapshot-first transaction which may write, keyed by file and enclosing
// function, with why it wants the snapshot and the test that pins its
// conflict handling. A new site fails the guard until it is added here.
var optimisticTxSites = map[string]string{
	"internal/service/tasks_transaction.go:legacyUnlockTransaction": "TestTasksUnlockLegacyCompletionLockOCCRaceWithBoundAdmission pauses after the legacy lock read. " +
		"OptimisticTx lets the successor clear and bind the lock, then rejects the stale unlock. " +
		"WithTx holds the writer at that barrier and the successor unlock returns busy.",
}

// txViolations scans production Go under root (the weft-local plugin) and
// reports code that steps around the store's transaction kinds:
//   - storage.OptimisticTx at a site missing from allowed;
//   - WithOptimisticTx or WithReadTx called directly, or a transaction begun
//     by hand, outside internal/storage;
//   - a writer-reservation helper offered to callers again.
func txViolations(t *testing.T, root string, allowed map[string]string) (violations []string, optimistic []string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		inStorage := strings.HasPrefix(rel, "internal/storage/")
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if strings.HasPrefix(fn.Name.Name, "Reserve") && strings.HasSuffix(fn.Name.Name, "Writer") && fn.Name.IsExported() {
				violations = append(violations, rel+": exported writer reservation "+fn.Name.Name+"; WithTx reserves")
			}
			if fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				at := rel + ":" + strconv.Itoa(fset.Position(call.Pos()).Line)
				recv, _ := sel.X.(*ast.Ident)
				switch sel.Sel.Name {
				case "OptimisticTx":
					// A store method named WithOptimisticTx that forwards is not a call site.
					if recv != nil && recv.Name == "storage" && !inStorage && fn.Name.Name != "WithOptimisticTx" {
						site := rel + ":" + fn.Name.Name
						optimistic = append(optimistic, site)
						if _, ok := allowed[site]; !ok {
							violations = append(violations, at+": storage.OptimisticTx at an unlisted site "+site)
						}
					}
				case "WithOptimisticTx", "WithReadTx":
					if !inStorage {
						violations = append(violations, at+": "+sel.Sel.Name+" called directly; use storage.ReadTx or storage.OptimisticTx")
					}
				case "BeginTx", "BeginConnTx":
					if !inStorage {
						violations = append(violations, at+": transaction begun by hand outside the store")
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatalf("scanned no Go files under %s", root)
	}
	return violations, optimistic
}

func TestTransactionsOpenThroughTheStoreKinds(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(root, "internal", "storage", "tx_kinds.go")); err != nil {
		t.Fatalf("guard anchor moved, update the guard: %v", err)
	}
	violations, optimistic := txViolations(t, root, optimisticTxSites)
	for _, v := range violations {
		t.Error(v)
	}
	// A listed site that no longer exists is a stale entry, not a pass.
	seen := map[string]bool{}
	for _, site := range optimistic {
		seen[site] = true
	}
	var stale []string
	for site := range optimisticTxSites {
		if !seen[site] {
			stale = append(stale, site)
		}
	}
	sort.Strings(stale)
	for _, site := range stale {
		t.Errorf("optimisticTxSites lists %s, which opens no optimistic transaction", site)
	}
}

// The scanner must report each kind of violation in a tree built to contain it.
func TestTxViolationsScannerSeesEachViolation(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/storage/sqlite/ok.go", "package a\nfunc f() { c.BeginTx(ctx, nil); s.WithReadTx(ctx, fn) }\n")
	write("service/listed.go", "package a\nfunc Listed() { storage.OptimisticTx(ctx, s, fn) }\n")
	write("service/plain.go", "package a\nfunc Plain() { s.WithTx(ctx, fn); storage.ReadTx(ctx, s, fn) }\n")
	write("service/skipped_test.go", "package a\nfunc T() { storage.OptimisticTx(ctx, s, fn); db.BeginTx(ctx, nil) }\n")
	allowed := map[string]string{"service/listed.go:Listed": "fixture"}
	if got, _ := txViolations(t, root, allowed); len(got) != 0 {
		t.Fatalf("sanctioned code reported: %v", got)
	}
	write("service/unlisted.go", "package a\nfunc Unlisted() { storage.OptimisticTx(ctx, s, fn) }\n")
	write("service/direct.go", "package a\nfunc Direct() { s.WithOptimisticTx(ctx, fn) }\n")
	write("service/begin.go", "package a\nfunc Begin() { conn.BeginTx(ctx, nil) }\n")
	write("service/reserve.go", "package a\nfunc ReserveTaskWriter() {}\n")
	got, _ := txViolations(t, root, allowed)
	joined := strings.Join(got, "\n")
	for _, want := range []string{"service/unlisted.go:2: storage.OptimisticTx at an unlisted site service/unlisted.go:Unlisted", "service/direct.go:2: WithOptimisticTx called directly", "service/begin.go:2: transaction begun by hand", "service/reserve.go: exported writer reservation ReserveTaskWriter"} {
		if !strings.Contains(joined, want) {
			t.Errorf("scanner missed %q in:\n%s", want, joined)
		}
	}
}
