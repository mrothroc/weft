package main

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"strconv"
	"strings"
)

// hostScopeInterpretationPaths is the complete production host surface changed
// by the workspace release. This pass needs no plugin-routing sink. Tests pin
// the budget; the separate import scan covers every production host package.
var hostScopeInterpretationPaths = []string{
	"internal/workspacebinding/bindings.go",
	"internal/plugin/plugin_env.go",
	"internal/plugin/plugin_env_allowlist.go",
	"internal/app/app_plugins.go",
	"internal/cli/workspace.go",
	"internal/cli/daemon_worker.go",
	"internal/cli/daemon_runtime.go",
	"internal/cli/daemon_plugin_oneshot.go",
	"internal/mcp/docs/topics.go",
}

func scopeInterpretationName(value string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(value, "_", ""), "-", ""))
	switch normalized {
	case "projectid", "projectids", "allprojects", "workspacescoperequired", "invalidscopearguments", "scopecontextunavailable":
		return true
	}
	return false
}

// checkHostScopeInterpretation rejects syntax and typed constants/fields that
// interpret plugin scope. Every definition/use is checked via go/types. The
// exact forwarded object also rejects aliases and every non-verbatim use.
// This is not general dataflow analysis: dynamic keys, reflection, encoded
// strings, aliases of neutrally named objects and interprocedural flow still
// require source review. No outbound routing sink is required.
func checkHostScopeInterpretation(fset *token.FileSet, f *ast.File, info *types.Info, path string) []violation {
	proxy := workspaceProxyObjects(f, info, path)
	var out []violation
	seen := map[token.Pos]bool{}
	record := func(n ast.Node, name string) {
		if seen[n.Pos()] {
			return
		}
		seen[n.Pos()] = true
		pos := fset.Position(n.Pos())
		out = append(out, violation{file: path, line: pos.Line, kind: "host-scope-interpretation", name: name, message: "host must transport neutral workspace context without reading, branching on, or declaring plugin project scope"})
	}
	if info.Defs == nil || info.Uses == nil {
		record(f, "semantic identifier information missing")
		return out
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil || proxy.allowed[n] {
			return false
		}
		if expr, ok := n.(ast.Expr); ok {
			if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				value := constant.StringVal(tv.Value)
				if scopeInterpretationName(value) {
					record(n, value)
				}
			}
		}
		switch x := n.(type) {
		case *ast.Ident:
			for _, obj := range []types.Object{info.Defs[x], info.Uses[x]} {
				if obj != nil && (scopeInterpretationName(obj.Name()) || proxy.objects[obj]) {
					record(x, obj.Name())
				}
			}
		case *ast.SelectorExpr:
			if selection := info.Selections[x]; selection != nil && selection.Kind() == types.FieldVal {
				typ := selection.Recv()
				for _, index := range selection.Index() {
					if ptr, ok := typ.(*types.Pointer); ok {
						typ = ptr.Elem()
					}
					st, ok := typ.Underlying().(*types.Struct)
					if !ok || index >= st.NumFields() {
						break
					}
					tag := strings.Split(reflect.StructTag(st.Tag(index)).Get("json"), ",")[0]
					if scopeInterpretationName(tag) {
						record(x, tag)
					}
					typ = st.Field(index).Type()
				}
			}
		case *ast.Field:
			if x.Tag != nil {
				tag, err := strconv.Unquote(x.Tag.Value)
				if err == nil {
					key := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
					if scopeInterpretationName(key) {
						record(x, key)
					}
				}
			}
		}
		return true
	})
	return out
}
