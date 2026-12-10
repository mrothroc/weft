//go:build unix

package cliartifact

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// R26's exact owned construction: creation/error check, stat/error check,
// directory/mode check, child selection and copy, in that order. Formatting
// differences are ignored.
const r26ParentConstruction = `
privateParent := filepath.Join(t.TempDir(), "wal-private")
if err := os.Mkdir(privateParent, 0700); err != nil { t.Fatal(err) }
privateInfo, privateErr := os.Stat(privateParent)
if privateErr != nil { t.Fatal(privateErr) }
if !privateInfo.IsDir() || privateInfo.Mode().Perm() != 0700 {
 t.Fatal("wal-private parent mode is not 0700")
}
sqliteCopy := filepath.Join(privateParent, "sqlite")
if err := os.CopyFS(sqliteCopy, os.DirFS(strings.TrimSpace(string(output)))); err != nil { t.Fatal(err) }
`

func r26Statements(raw string) ([]ast.Stmt, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "construction.go", "package fixture\nfunc fixture(){"+raw+"}", 0)
	if err != nil {
		return nil, err
	}
	return f.Decls[0].(*ast.FuncDecl).Body.List, nil
}
func r26StatementShape(statements []ast.Stmt) (string, error) {
	var out bytes.Buffer
	for _, statement := range statements {
		if err := format.Node(&out, token.NewFileSet(), statement); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}
func r26CheckPrivateParent(statements []ast.Stmt, construction string) error {
	expected, err := r26Statements(construction)
	if err != nil {
		return err
	}
	want, err := r26StatementShape(expected)
	if err != nil {
		return err
	}
	matches := 0
	for i := 0; i+len(expected) <= len(statements); i++ {
		shape, err := r26StatementShape(statements[i : i+len(expected)])
		if err != nil {
			return err
		}
		if shape == want {
			matches++
		}
	}
	if matches != 1 {
		return fmt.Errorf("r26_refused: missing unique owned 0700 WAL replacement parent: matches=%d", matches)
	}
	return nil
}
func r26FunctionStatements(raw []byte, name string) ([]ast.Stmt, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "placed.go", raw, 0)
	if err != nil {
		return nil, err
	}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn.Body.List, nil
		}
	}
	return nil, fmt.Errorf("r26_refused: missing WAL function %s", name)
}
func r26DispatcherStatements(raw []byte) ([]ast.Stmt, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "probe.go", raw, 0)
	if err != nil {
		return nil, err
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "bFutureOwnerCases" {
				continue
			}
			if len(value.Values) != 1 {
				return nil, fmt.Errorf("r26_refused: dispatcher value shape")
			}
			literal, ok := value.Values[0].(*ast.BasicLit)
			if !ok {
				return nil, fmt.Errorf("r26_refused: dispatcher is not literal")
			}
			cases, err := strconv.Unquote(literal.Value)
			if err != nil {
				return nil, err
			}
			statements, err := r26Statements("switch scenario{" + cases + "}")
			if err != nil {
				return nil, err
			}
			for _, statement := range statements[0].(*ast.SwitchStmt).Body.List {
				clause := statement.(*ast.CaseClause)
				if len(clause.List) == 1 {
					if id, ok := clause.List[0].(*ast.BasicLit); ok && id.Value == `"B008"` {
						return clause.Body, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("r26_refused: missing B008 dispatcher")
}
func testBR26PrivateParent(t *testing.T) {
	root, err := os.OpenRoot(RepositoryPath("."))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	const placed = "internal/cli/processtest/adhoc_enroll_wal_race_test.go"
	const wrapper = "internal/cli/processtest/enrollment_shared_test.go"
	const builder = "internal/testutil/enrollmenttest/wal_overlay_unix.go"
	const shared = "internal/testutil/enrollmenttest/wal_build_unix.go"
	t.Run("shared_route", func(t *testing.T) {
		for _, site := range []struct{ file, function, call string }{
			{placed, "TestAdhocEnrollConcurrentWALRecovery", "buildEnrollmentWALOverlay(t)"},
			{wrapper, "buildEnrollmentWALOverlay", "enrollmenttest.BuildWALOverlay(t)"},
			{builder, "BuildWALOverlay", "buildWALOverlay(t, dir, nil)"},
			{builder, "buildWALOverlay", "composeWAL(t, dir, changes)"},
			{shared, "composeWAL", "copyWALModule(t, dir, inputs)"},
			{"internal/testutil/cliartifact/phase2_b_owner_probe_test.go", "", "buildEnrollmentWALOverlay(t)"},
		} {
			raw, err := root.ReadFile(site.file)
			if err != nil {
				t.Fatal(err)
			}
			var body []ast.Stmt
			if site.function == "" {
				body, err = r26DispatcherStatements(raw)
			} else {
				body, err = r26FunctionStatements(raw, site.function)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := r26StatementShape(body)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(got, site.call) != 1 {
				t.Fatalf("r26_refused: %s must call %s", site.function, site.call)
			}
		}
	})
	t.Run("shared_construction", func(t *testing.T) {
		raw, err := root.ReadFile(shared)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := r26FunctionStatements(raw, "copyWALModule")
		if err != nil {
			t.Fatal(err)
		}
		construction := strings.Replace(r26ParentConstruction, "t.TempDir()", "dir", 1)
		if err := r26CheckPrivateParent(statements, construction); err != nil {
			t.Fatal(err)
		}
	})
	for _, tc := range []struct{ name, raw string }{
		{"removed_parent", `sqliteCopy := filepath.Join(t.TempDir(), "sqlite")
if err := os.CopyFS(sqliteCopy, os.DirFS(strings.TrimSpace(string(output)))); err != nil { t.Fatal(err) }`},
		{"wrong_mode", strings.Replace(r26ParentConstruction, "0700", "0755", 1)},
		{"unchecked_stat", strings.Replace(r26ParentConstruction, "if privateErr != nil { t.Fatal(privateErr) }", "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statements, err := r26Statements(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			err = r26CheckPrivateParent(statements, r26ParentConstruction)
			if err == nil || !strings.HasPrefix(err.Error(), "r26_refused:") {
				t.Fatalf("invalid private parent admitted: %v", err)
			}
			t.Log("WATCHED", err)
		})
	}
}
