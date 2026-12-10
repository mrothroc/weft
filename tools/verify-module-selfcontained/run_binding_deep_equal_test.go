package main

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

type deepGuardImports struct {
	types.Importer
	core *types.Package
}

func (i deepGuardImports) Import(path string) (*types.Package, error) {
	if path == i.core.Path() {
		return i.core, nil
	}
	return i.Importer.Import(path)
}
func TestBindingGuardDeepEqualControls(t *testing.T) {
	core := types.NewPackage("wefthq.dev/weft/core/executor", "executor")
	for _, name := range []string{"RunBinding", "LeaseBinding"} {
		obj := types.NewTypeName(token.NoPos, core, name, nil)
		types.NewNamed(obj, types.NewStruct(nil, nil), nil)
		core.Scope().Insert(obj)
	}
	core.MarkComplete()
	for _, tc := range []struct {
		name, imports, body string
		want                bool
	}{
		{"direct", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b executor.RunBinding){ _=reflect.DeepEqual(a,b) }`, true},
		{"import-alias", `import(r "reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b executor.LeaseBinding){ _=r.DeepEqual(a,b) }`, true},
		{"dot-import", `import(. "reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b executor.RunBinding){ _=DeepEqual(a,b) }`, true},
		{"local-alias", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b executor.RunBinding){ same:=reflect.DeepEqual; _=same(a,b) }`, true},
		{"global-chain", `import("reflect"; "wefthq.dev/weft/core/executor")`, `var same=reflect.DeepEqual; var again=same; func test(a,b executor.RunBinding){ _=again(a,b) }`, true},
		{"pointer", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b *executor.RunBinding){ _=reflect.DeepEqual(a,b) }`, true},
		{"nested-array", `import("reflect"; "wefthq.dev/weft/core/executor")`, `type Box struct{ V [2]*executor.LeaseBinding }; func test(a,b Box){ _=reflect.DeepEqual(a,b) }`, true},
		{"slice", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b []executor.RunBinding){ _=reflect.DeepEqual(a,b) }`, true},
		{"map-value", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b map[string]*executor.LeaseBinding){ _=reflect.DeepEqual(a,b) }`, true},
		{"map-key", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b map[*executor.RunBinding]string){ _=reflect.DeepEqual(a,b) }`, true},
		{"interface-conversion", `import("reflect"; "wefthq.dev/weft/core/executor")`, `func test(a,b executor.RunBinding){ _=reflect.DeepEqual(any(a),any(b)) }`, true},
		{"unrelated", `import "reflect"`, `func test(a,b []string){ _=reflect.DeepEqual(a,b) }`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fixture.go", "package fixture\n"+tc.imports+"\n"+tc.body, 0)
			if err != nil {
				t.Fatal(err)
			}
			info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
			config := types.Config{Importer: deepGuardImports{importer.Default(), core}}
			if _, err := config.Check("fixture", fset, []*ast.File{file}, info); err != nil {
				t.Fatal(err)
			}
			problems := bindingEqualityProblems(fset, file, info)
			found := false
			for _, problem := range problems {
				if strings.Contains(problem, "reflect.DeepEqual") {
					found = true
				}
			}
			if found != tc.want {
				t.Fatalf("DeepEqual detection=%v want=%v problems=%v", found, tc.want, problems)
			}
		})
	}
}

// Reflection follows pointers and containers, unlike language-level equality.
func bindingDeepIdentity(typ types.Type, seen map[types.Type]bool) bool {
	if typ == nil {
		return false
	}
	typ = types.Unalias(typ)
	if seen[typ] {
		return false
	}
	seen[typ] = true
	if bindingGuardIdentity(typ) {
		return true
	}
	switch value := typ.Underlying().(type) {
	case *types.Pointer:
		return bindingDeepIdentity(value.Elem(), seen)
	case *types.Array:
		return bindingDeepIdentity(value.Elem(), seen)
	case *types.Slice:
		return bindingDeepIdentity(value.Elem(), seen)
	case *types.Map:
		return bindingDeepIdentity(value.Key(), seen) || bindingDeepIdentity(value.Elem(), seen)
	case *types.Struct:
		for n := 0; n < value.NumFields(); n++ {
			if bindingDeepIdentity(value.Field(n).Type(), seen) {
				return true
			}
		}
	}
	return false
}
func bindingDeepEqualFunction(expr ast.Expr, info *types.Info, aliases map[types.Object]bool) bool {
	var object types.Object
	switch value := ast.Unparen(expr).(type) {
	case *ast.Ident:
		object = info.ObjectOf(value)
	case *ast.SelectorExpr:
		object = info.ObjectOf(value.Sel)
	}
	if object == nil {
		return false
	}
	if aliases[object] {
		return true
	}
	fn, ok := object.(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "reflect" && fn.Name() == "DeepEqual"
}

// Import aliases, dot imports and direct/chained function-variable aliases are
// checked. Arbitrary higher-order calls and dynamic interface values are outside
// this static guard's reach; it makes no interprocedural provenance claim.
func bindingDeepEqualAliases(file *ast.File, info *types.Info) map[types.Object]bool {
	aliases := map[types.Object]bool{}
	for {
		before := len(aliases)
		ast.Inspect(file, func(node ast.Node) bool {
			switch value := node.(type) {
			case *ast.ValueSpec:
				for n, rhs := range value.Values {
					if n < len(value.Names) && bindingDeepEqualFunction(rhs, info, aliases) {
						aliases[info.ObjectOf(value.Names[n])] = true
					}
				}
			case *ast.AssignStmt:
				for n, rhs := range value.Rhs {
					if n < len(value.Lhs) && bindingDeepEqualFunction(rhs, info, aliases) {
						if lhs, ok := value.Lhs[n].(*ast.Ident); ok {
							aliases[info.ObjectOf(lhs)] = true
						}
					}
				}
			}
			return true
		})
		if len(aliases) == before {
			return aliases
		}
	}
}
func bindingDeepEqualOperandType(expr ast.Expr, info *types.Info) types.Type {
	if call, ok := ast.Unparen(expr).(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType() {
		return bindingDeepEqualOperandType(call.Args[0], info)
	}
	return info.TypeOf(expr)
}

func TestBindingGuardDeepEqualInsideEqual(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "equal.go", `package executor
import "reflect"
type RunBinding struct{}
func(a RunBinding)Equal(b RunBinding)bool{return reflect.DeepEqual(a,b)}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	config := types.Config{Importer: importer.Default()}
	if _, err := config.Check("wefthq.dev/weft/core/executor", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	if len(bindingEqualityProblems(fset, file, info)) == 0 {
		t.Fatal("DeepEqual escaped through core Equal implementation")
	}
}
