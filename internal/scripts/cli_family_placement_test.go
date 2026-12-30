package scripts

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// Keep the pre-split inventory independent of discovery. Include child entry
// points even when they do nothing in a normal top-level test invocation.
func TestCLIFamilyPlacement(t *testing.T) {
	data, err := os.ReadFile("testdata/cli-family-tests.txt")
	if err != nil {
		t.Fatal(err)
	}
	type location struct{ pkg, constraint string }
	want := map[string]location{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || want[fields[1]].pkg != "" {
			t.Fatalf("invalid family inventory line %q", line)
		}
		want[fields[1]] = location{fields[0], fields[2]}
	}
	if len(want) != 129 {
		t.Fatalf("incomplete CLI family inventory: %d tests", len(want))
	}
	seen := map[string]string{}
	for _, pkg := range []string{"cli", "enrolltest", "foregroundtest", "recoverytest"} {
		dir := "../cli"
		if pkg != "cli" {
			dir = path.Join(dir, pkg)
		}
		files, err := fs.Glob(os.DirFS(dir), "*_test.go")
		if err != nil || len(files) == 0 {
			t.Fatalf("no tests in %s: %v", dir, err)
		}
		for _, file := range files {
			filename := path.Join(dir, file)
			tree, err := parser.ParseFile(token.NewFileSet(), filename, nil, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			constraint := "-"
			for _, group := range tree.Comments {
				if group.Pos() > tree.Package {
					break
				}
				for _, comment := range group.List {
					if value, ok := strings.CutPrefix(comment.Text, "//go:build "); ok {
						constraint = value
					}
				}
			}
			for _, d := range tree.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
					continue
				}
				name := fn.Name.Name
				if expected, tracked := want[name]; tracked {
					if prev := seen[name]; prev != "" {
						t.Errorf("duplicate %s in %s and %s", name, prev, filename)
					}
					seen[name] = filename
					if got := (location{pkg, constraint}); got != expected {
						t.Errorf("%s in %s has %v, want %v", name, filename, got, expected)
					}
					continue
				}
				if pkg == "cli" && name == "TestAdhocEnrollScopeRefusalBeforePlacementAllocation" && file == "adhoc_preflight_order_test.go" {
					continue
				}
				if pkg == "cli" && file == "recovery_credentials_test.go" && name == "TestWorkspaceRecoveryReclaimRefusesWorkerCredential" {
					continue
				}
				if (strings.HasPrefix(name, "TestWorkspaceRecovery") || strings.HasPrefix(file, "workspace_recovery")) && pkg != "recoverytest" {
					t.Errorf("%s in %s belongs in recoverytest", name, filename)
				}
				if (strings.HasPrefix(name, "TestAdhocEnroll") || strings.HasPrefix(name, "TestB1Enrollment") || strings.HasPrefix(file, "adhoc_enroll") || strings.HasPrefix(file, "b1_enrollment") || file == "enrollment_shared_test.go") && pkg != "enrolltest" {
					t.Errorf("%s in %s belongs in enrolltest", name, filename)
				}
			}
		}
	}
	for name, expected := range want {
		if seen[name] == "" {
			t.Errorf("missing %s in %s", name, expected.pkg)
		}
	}
}

// TestCLIFixtureAccess rejects calls and function values, including references
// from inside cli itself. Parse only files containing a candidate symbol.
func TestCLIFixtureAccess(t *testing.T) {
	const definition = "internal/cli/fixture_access.go"
	names := map[string]bool{"RegisteredDispatchForTest": false, "DispatchForTest": false,
		"RecoveryForTest": false, "BindRecoveryForTest": false, "OpenRecoveryForTest": false,
		"BindDispatchForTest": false, "NewDispatchForTest": false,
		"CommandExitCodeForTest": false, "ListRecoveryForTest": false,
		"RecoveryEntryForTest": false, "RecoveryHoldForTest": false,
	}
	root := os.DirFS("../..")
	scanned := 0
	err := fs.WalkDir(root, ".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		scanned++
		raw, err := fs.ReadFile(root, file)
		if err != nil {
			return err
		}
		if !bytes.Contains(raw, []byte("ForTest")) {
			return nil
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, raw, 0)
		if err != nil {
			return err
		}
		allowed := map[*ast.Ident]bool{}
		if file == definition {
			for _, decl := range tree.Decls {
				switch v := decl.(type) {
				case *ast.FuncDecl:
					allowed[v.Name] = true
				case *ast.GenDecl:
					for _, spec := range v.Specs {
						if typ, ok := spec.(*ast.TypeSpec); ok {
							allowed[typ.Name] = true
						}
					}
				}
			}
		}
		ast.Inspect(tree, func(node ast.Node) bool {
			id, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			if _, tracked := names[id.Name]; tracked {
				if !allowed[id] {
					t.Errorf("%s: production reference to %s", file, id.Name)
				} else {
					names[id.Name] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned == 0 {
		t.Fatal("empty production inventory")
	}
	for name, found := range names {
		if !found {
			t.Errorf("missing %s in %s", name, definition)
		}
	}
}
