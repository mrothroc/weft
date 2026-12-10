package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"testing"
)

func cliProcessExitSites(filename string, source []byte) []string {
	file, err := parser.ParseFile(token.NewFileSet(), filename, source, 0)
	if err != nil {
		return []string{err.Error()}
	}
	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		if path != "os" && path != "log" {
			continue
		}
		name := path
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imports[name] = path
	}
	var violations []string
	for _, declaration := range file.Decls {
		name := "<package>"
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if target, ok := call.Fun.(*ast.Ident); ok && target.Name == "exitCLIProcess" {
					expected := "false"
					if filename == "worker_log_capture.go" || filename == "worker_log_collector_v2.go" {
						expected = "true"
					}
					flag := ""
					if len(call.Args) == 2 {
						if value, ok := call.Args[1].(*ast.Ident); ok {
							flag = value.Name
						}
					}
					if flag != expected {
						violations = append(violations, filename+":"+name+": exit evidence classification")
					}
				}
			}
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			qualifier, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			owner := imports[qualifier.Name]
			if (owner == "os" && selector.Sel.Name == "Exit") || (owner == "log" && strings.HasPrefix(selector.Sel.Name, "Fatal")) {
				if filename != "command_exit.go" || name != "exitCLIProcess" {
					violations = append(violations, filename+":"+name)
				}
			}
			return true
		})
	}
	return violations
}

func TestM0CLIProcessExitsHaveOneOwner(t *testing.T) {
	source, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	err = fs.WalkDir(source.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := source.ReadFile(path)
		if err != nil {
			return err
		}
		if sites := cliProcessExitSites(path, data); len(sites) != 0 {
			t.Errorf("process exit bypasses cleanup owner: %v", sites)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	control := []byte("package p; import process \"os\"; func bypass(){ terminate := process.Exit; terminate(1) }")
	if len(cliProcessExitSites("worker_log_capture.go", []byte("package p; func fuse(){exitCLIProcess(1, false)}"))) == 0 {
		t.Fatal("emergency completion escaped audit")
	}
	if len(cliProcessExitSites("other.go", control)) == 0 {
		t.Fatal("exit alias bypass escaped audit")
	}
}
