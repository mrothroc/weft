package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"sync"
	"testing"
)

type scopeFixtureImporter map[string]*types.Package

func (p scopeFixtureImporter) Import(path string) (*types.Package, error) {
	if pkg := p[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("fixture package missing: %s", path)
}

var scopeProxyImports = sync.OnceValues(func() (scopeFixtureImporter, error) {
	fset := token.NewFileSet()
	imports := scopeFixtureImporter{}
	for path, source := range map[string]string{
		"fmt":                             `package fmt; func Printf(s string,a ...any)(int,error){return 0,nil}`,
		"strings":                         `package strings; func ToLower(s string)string{return s}`,
		"github.com/spf13/cobra":          `package cobra; type Command struct {RunE func(*Command,[]string)error}`,
		"wefthq.dev/weft/internal/plugin": `package plugin; type EntityRequest struct{Entity string;Body map[string]string}`,
	} {
		f, err := parser.ParseFile(fset, path+".go", source, 0)
		if err != nil {
			return nil, fmt.Errorf("fixture package %s: %w", path, err)
		}
		cfg := types.Config{}
		pkg, err := cfg.Check(path, fset, []*ast.File{f}, nil)
		if err != nil {
			return nil, fmt.Errorf("fixture package %s: %w", path, err)
		}
		imports[path] = pkg
	}
	return imports, nil
})

func scopeProxyFixture(t *testing.T, command, name, extra string) []violation {
	t.Helper()
	imports, err := scopeProxyImports()
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	verb := "assigned to"
	result := ""
	if command == "Unassign" {
		verb = "removed from"
		result = `_ = f.PrintItem(map[string]string{"workspace":wsName,"project":NAME,"action":"unassigned"})`
	}
	source := `package cli
 import("fmt";"strings";"github.com/spf13/cobra";"wefthq.dev/weft/internal/plugin")
 type Formatter struct{}
 func NewFormatter(*cobra.Command)*Formatter{return &Formatter{}}
 func(*Formatter)PrintItem(any)error{return nil}
 var _ = strings.ToLower
 var workspaceCOMMANDCmd = &cobra.Command{RunE:func(cmd *cobra.Command,args []string)error{
 wsName := args[0]
 NAME := args[1]
 _ = plugin.EntityRequest{Entity:"workspace_assignments",Body:map[string]string{"workspace_name":wsName,"project_id":NAME}}
 f := NewFormatter(cmd); _ = f
 RESULT
 fmt.Printf("Project %s VERB workspace %q.\n", NAME, wsName)
 EXTRA
 return nil
 }}
 `
	source = strings.NewReplacer("COMMAND", command, "VERB", verb, "RESULT", result, "EXTRA", extra).Replace(source)
	source = strings.ReplaceAll(source, "NAME", name)
	f, err := parser.ParseFile(fset, "workspace.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	cfg := types.Config{Importer: imports}
	if _, err := cfg.Check("wefthq.dev/weft/internal/cli", fset, []*ast.File{f}, info); err != nil {
		t.Fatal(err)
	}
	return checkHostScopeInterpretation(fset, f, info, "internal/cli/workspace.go")
}

func TestHostScopeExactForwardingObject(t *testing.T) {
	for _, command := range []string{"Assign", "Unassign"} {
		for _, name := range []string{"projectID", "projectId", "project_id", "allProjects", "opaqueArgument"} {
			t.Run(command+"/"+name, func(t *testing.T) {
				if got := scopeProxyFixture(t, command, name, ""); len(got) != 0 {
					t.Fatalf("verbatim forwarding/echo rejected: %+v", got)
				}
			})
		}
	}
}

func TestHostScopeForwardingObjectOtherUsesFail(t *testing.T) {
	for _, name := range []string{"projectID", "projectId", "project_id", "allProjects", "opaqueArgument"} {
		for _, extra := range []string{
			`if NAME == "" {}`,
			`_ = strings.ToLower(NAME)`,
			`x := NAME; _ = x`,
			`_ = NAME == ""`,
			`NAME = "other"`,
			`_ = NAME + "x"`,
			`_ = NAME[0]`,
			`_ = NAME[:]`,
			`_ = []byte(NAME)`,
			`fmt.Printf("extra %s",NAME)`,
			`{ NAME := "shadow"; _ = NAME }`,
		} {
			// A neutral, unrelated shadow is not the watched object and has no scope name.
			if name == "opaqueArgument" && strings.Contains(extra, "shadow") {
				continue
			}
			t.Run(name+"/"+extra, func(t *testing.T) {
				if got := scopeProxyFixture(t, "Assign", name, extra); len(got) == 0 {
					t.Fatalf("forbidden forwarding-object use escaped: %s", extra)
				}
			})
		}
	}
}
