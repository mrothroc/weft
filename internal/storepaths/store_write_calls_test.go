package storepaths

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const sqliteStoreImport = "wefthq.dev/weft/plugins/weft-local/sqlitestore"

type newForWriteSite struct {
	file         string
	line, column int
}

// Each entry must name a deliberate write or initialization and explain why
// it may create the selected store. Coordinates identify the individual use.
var newForWriteAllowlist = map[newForWriteSite]string{
	{"plugins/weft-local/servicetest/servicetest.go", 97, 21}: "Initializes an explicitly selected store for service test fixtures.",
}

func scanNewForWriteUses(root fs.FS, allowlist map[newForWriteSite]string) error {
	for site, reason := range allowlist {
		if strings.TrimSpace(reason) == "" || strings.ContainsAny(reason, "\r\n") {
			return fmt.Errorf("%s:%d:%d needs a one-line reason for using sqlitestore.NewForWrite", site.file, site.line, site.column)
		}
	}
	return fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return fs.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		source, err := fs.ReadFile(root, name)
		if err != nil || !bytes.Contains(source, []byte("NewForWrite")) {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			return err
		}
		for _, pos := range newForWriteUses(name, file) {
			location := fset.PositionFor(pos, false)
			if _, ok := allowlist[newForWriteSite{name, location.Line, location.Column}]; !ok {
				return fmt.Errorf("%s: sqlitestore.NewForWrite is outside the deliberate-write allowlist", location)
			}
		}
		return nil
	})
}

// Count references as well as direct calls so assigning the constructor to a
// variable cannot hide its use from the guard.
func newForWriteUses(name string, file *ast.File) []token.Pos {
	aliases := make(map[string]bool)
	samePackage := path.Dir(name) == "plugins/weft-local/sqlitestore"
	for _, imp := range file.Imports {
		importPath, _ := strconv.Unquote(imp.Path.Value)
		if importPath == sqliteStoreImport {
			alias := "sqlitestore"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			aliases[alias] = true
		}
	}

	var uses []token.Pos
	selectorFields := make(map[*ast.Ident]bool)
	for node := range ast.Preorder(file) {
		switch expr := node.(type) {
		case *ast.SelectorExpr:
			if expr.Sel.Name != "NewForWrite" {
				continue
			}
			selectorFields[expr.Sel] = true
			if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Obj == nil && aliases[pkg.Name] {
				uses = append(uses, expr.Sel.Pos())
			}
		case *ast.Ident:
			if expr.Name != "NewForWrite" || selectorFields[expr] || (!samePackage && !aliases["."]) {
				continue
			}
			if expr.Obj == nil {
				uses = append(uses, expr.Pos())
			} else if decl, ok := expr.Obj.Decl.(*ast.FuncDecl); samePackage && ok && decl.Recv == nil && expr != decl.Name {
				uses = append(uses, expr.Pos())
			}
		}
	}
	return uses
}

func TestNewForWriteCallSites(t *testing.T) {
	if err := scanNewForWriteUses(os.DirFS("../.."), newForWriteAllowlist); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, imp, body string }{
		{"unlisted-call", strconv.Quote(sqliteStoreImport), "sqlitestore.NewForWrite(ctx, db, root, false)"},
		{"aliased-call", "local " + strconv.Quote(sqliteStoreImport), "local.NewForWrite(ctx, db, root, false)"},
		{"dot-import", ". " + strconv.Quote(sqliteStoreImport), "NewForWrite(ctx, db, root, false)"},
		{"indirect-call", strconv.Quote(sqliteStoreImport), "open := sqlitestore.NewForWrite; open(ctx, db, root, false)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			source := "package fixture\nimport " + tc.imp + "\nfunc read() { " + tc.body + " }\n"
			if err := os.WriteFile(filepath.Join(root, "read.go"), []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
			err := scanNewForWriteUses(os.DirFS(root), newForWriteAllowlist)
			if err == nil || !strings.Contains(err.Error(), "read.go:3:") ||
				!strings.Contains(err.Error(), "sqlitestore.NewForWrite is outside the deliberate-write allowlist") {
				t.Fatalf("unlisted use was not reported: %v", err)
			}
			t.Logf("detected: %v", err)
		})
	}
}
