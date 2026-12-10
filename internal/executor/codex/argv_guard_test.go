package codex

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"golang.org/x/mod/modfile"
)

const codexArgvOwner = "internal/executor/codex/argv.go"

func TestCodexArgvOwner(t *testing.T) {
	for _, finding := range scanCodexArgv(t, os.DirFS("../../..")) {
		t.Errorf("%s constructs Codex argv outside buildCodexArgs", finding)
	}
}

func TestCodexArgvGuardMutation(t *testing.T) {
	corpus := fstest.MapFS{
		"go.work":               {Data: []byte("go 1.27.0\nuse (\n.\n./core\n./sdlc-contract\n)\n")},
		"core/base.go":          {Data: []byte("package core")},
		"sdlc-contract/base.go": {Data: []byte("package contract")},
		codexArgvOwner: {Data: []byte(`package codex
func buildCodexArgs() []string { return []string{"exec", "-c", "approval_policy=never", "-c", "sandbox_mode=read-only"} }
`)},
	}
	if got := scanCodexArgv(t, corpus); len(got) != 0 {
		t.Fatalf("clean corpus: %v", got)
	}
	corpus["core/alternate.go"] = &fstest.MapFile{Data: []byte(`package core
import process "os/exec"
func alternate() { process.Command("codex", "exec", "resume", "fixture") }
`)}
	corpus["sdlc-contract/alternate.go"] = &fstest.MapFile{Data: []byte(`package contract
func alternate() []string { return append([]string{}, "exec", "-") }
`)}
	got := scanCodexArgv(t, corpus)
	want := []string{"core/alternate.go:3:20", "sdlc-contract/alternate.go:2:36"}
	if !slices.Equal(got, want) {
		t.Fatalf("guard mutation: got %v, want %v", got, want)
	}
	t.Logf("alternate constructors detected at %v", got)
}

func scanCodexArgv(t *testing.T, corpus fs.FS) []string {
	t.Helper()
	raw, err := fs.ReadFile(corpus, "go.work")
	if err != nil {
		t.Fatal(err)
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(work.Use) == 0 {
		t.Fatal("empty Go workspace")
	}
	modules := map[string]bool{}
	for _, use := range work.Use {
		modules[path.Clean(use.Path)] = true
	}
	var findings []string
	for _, use := range work.Use {
		module := path.Clean(use.Path)
		var scanned int
		err := fs.WalkDir(corpus, module, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if name != module && (modules[name] || skipCodexScanDir(entry.Name())) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			scanned++
			data, err := fs.ReadFile(corpus, name)
			if err != nil {
				return err
			}
			fileSet := token.NewFileSet()
			file, err := parser.ParseFile(fileSet, name, data, 0)
			if err != nil {
				return err
			}
			findings = append(findings, codexArgvFindings(fileSet, file, name)...)
			return nil
		})
		if err != nil || scanned == 0 {
			t.Fatalf("scan Go module %s: %d source files, %v", module, scanned, err)
		}
	}
	slices.Sort(findings)
	return findings
}

func skipCodexScanDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
		name == "vendor" || name == "testdata" || name == "test" || name == "testutil"
}

func codexArgvFindings(fileSet *token.FileSet, file *ast.File, name string) []string {
	commandImports := map[string]bool{}
	for _, imp := range file.Imports {
		if stringLiteral(imp.Path) == "os/exec" {
			local := "exec"
			if imp.Name != nil {
				local = imp.Name.Name
			}
			commandImports[local] = true
		}
	}
	var findings []string
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		if name == codexArgvOwner && fn != nil && fn.Name.Name == "buildCodexArgs" {
			continue
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			if codexArgvNode(node, commandImports) && !codexVersionCommand(node, name, fn) {
				findings = append(findings, fileSet.Position(node.Pos()).String())
			}
			return true
		})
	}
	return findings
}

// Direct command literals and ordinary argv assembly are visible to this guard.
// Generic forwarding and arbitrarily computed command names require review.
func codexArgvNode(node ast.Node, commandImports map[string]bool) bool {
	switch n := node.(type) {
	case *ast.CompositeLit:
		if _, isSlice := n.Type.(*ast.ArrayType); isSlice && len(n.Elts) > 0 {
			return stringLiteral(n.Elts[0]) == "exec"
		}
		for _, elt := range n.Elts {
			if field, ok := elt.(*ast.KeyValueExpr); ok && identName(field.Key) == "Binary" && isCodexName(field.Value) {
				return true
			}
		}
	case *ast.CallExpr:
		if identName(n.Fun) == "append" {
			return len(n.Args) > 1 && stringLiteral(n.Args[1]) == "exec"
		}
		if sel, ok := n.Fun.(*ast.SelectorExpr); ok && commandImports[identName(sel.X)] {
			switch sel.Sel.Name {
			case "Command":
				return hasCodexCommand(n.Args)
			case "CommandContext":
				return len(n.Args) > 0 && hasCodexCommand(n.Args[1:])
			}
		}
	}
	return false
}

func hasCodexCommand(args []ast.Expr) bool {
	return len(args) > 0 && isCodexName(args[0]) || len(args) > 1 && stringLiteral(args[1]) == "exec"
}

func isCodexName(expr ast.Expr) bool {
	name := path.Base(stringLiteral(expr))
	return name == "codex" || name == "codex.exe"
}

func codexVersionCommand(node ast.Node, file string, fn *ast.FuncDecl) bool {
	call, ok := node.(*ast.CallExpr)
	return ok && fn != nil && file == "internal/install/codex_version.go" &&
		fn.Name.Name == "defaultCodexVersionProbe" && len(call.Args) == 3 && stringLiteral(call.Args[2]) == "--version"
}

func identName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func stringLiteral(expr ast.Expr) string {
	if lit, ok := expr.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		value, _ := strconv.Unquote(lit.Value)
		return value
	}
	return ""
}
