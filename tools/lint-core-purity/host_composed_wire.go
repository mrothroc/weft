package main

// host_composed_wire.go guards the projects/dispatch host→plugin wire the same
// way the knowledge-ontology guard protects the knowledge surface: the neutral
// host must never COMPOSE a plugin-domain scope literal (project_id and its
// non-"task" siblings) into a params map/blob it routes to a plugin component.
// This is the host-speaks-plugin-wire leak class that was fixed for knowledge
// by moving the literal plugin-side and forwarding a neutral scope key.
//
// Scope of the check — three deliberate boundaries:
//
//  1. FORBIDDEN KEYS are project_id / epic_id / journey_id / release_id only.
//     "task_id" is intentionally NOT forbidden: "task" is core vocabulary, and
//     the key appears pervasively as slog log-fields, host DTO json tags, and
//     the host hydrator context key — none of which are plugin-wire leaks.
//
//  2. "DESTINED FOR A PLUGIN COMPONENT" is inferred by function-scoped
//     co-occurrence with a plugin-component routing sink (RouteComponent /
//     RouteResource / a ResourceProvider.Query / a storageclient Send*). A
//     forbidden-key composition is flagged only inside a function that also
//     routes to a plugin component. Host-internal arg maps that never cross to a
//     plugin — e.g. DaemonTool.DispatchTask building args for the host's own
//     Handle(action=enqueue) — reach no such sink and are correctly not flagged.
//
//  3. EntityRequest bodies are EXEMPT. The field names inside an
//     EntityRequest{Body: {...}} are the storage plugin's OWNED entity schema
//     which the host proxies verbatim — identical in kind to the
//     proxy-generated entity commands. That is plugin-owned vocabulary on a
//     plugin-owned surface, not a host-invented plugin-wire key.
//
// Tests exercising plugin behavior may carry these literals freely: the check
// runs on production files only (the caller skips *_test.go), matching the
// existing lint-core-purity convention.

import (
	"go/ast"
	"go/token"
	"strconv"
)

// forbiddenWireDomainKeys are plugin-domain scope identifiers the host must not
// compose into a plugin-component params map. See the file doc for why task_id
// is excluded.
var forbiddenWireDomainKeys = map[string]string{
	"project_id": "project scope is plugin-domain vocabulary; the host must not compose it into a plugin-component params map — route a neutral scope and let the plugin own the domain key (see the knowledge-search precedent)",
	"epic_id":    "epic scope is plugin-domain vocabulary; the host must not compose it into a plugin-component params map",
	"journey_id": "journey scope is plugin-domain vocabulary; the host must not compose it into a plugin-component params map",
	"release_id": "release scope is plugin-domain vocabulary; the host must not compose it into a plugin-component params map",
}

// routingSinkSelectors name the plugin-component routing calls whose presence in
// a function marks maps composed in that function as destined for a plugin
// component. Kept to the component-routing surface so host-internal arg maps
// (which reach the host's own Handle, not these) are not flagged.
var routingSinkSelectors = map[string]bool{
	"RouteComponent":    true,
	"RouteResource":     true,
	"Query":             true,
	"Send":              true,
	"SendAndDecode":     true,
	"SendListAndDecode": true,
}

// checkHostComposedPluginWire flags forbidden-domain-key compositions inside
// functions that route to a plugin component, excluding EntityRequest bodies.
func checkHostComposedPluginWire(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool) []violation {
	var out []violation
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if !functionHasRoutingSink(fn.Body) {
			continue
		}
		exempt := entityRequestBodyMaps(fn.Body)
		out = append(out, forbiddenWireCompositions(fset, path, fn.Body, exempt, allowed)...)
	}
	return out
}

// functionHasRoutingSink reports whether the body calls a plugin-component
// routing sink.
func functionHasRoutingSink(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && routingSinkSelectors[sel.Sel.Name] {
			found = true
			return false
		}
		return true
	})
	return found
}

// entityRequestBodyMaps returns the set of map composite literals that are the
// Body value of an EntityRequest composite literal — the plugin-owned entity
// schema the host proxies verbatim.
func entityRequestBodyMaps(body *ast.BlockStmt) map[ast.Node]bool {
	exempt := map[ast.Node]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok || !compositeLitTypeName(cl, "EntityRequest") {
			return true
		}
		for _, elt := range cl.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Body" {
				if bodyLit, ok := kv.Value.(*ast.CompositeLit); ok {
					exempt[bodyLit] = true
				}
			}
		}
		return true
	})
	return exempt
}

// compositeLitTypeName reports whether the composite literal's type is a bare or
// package-qualified type with the given name (e.g. EntityRequest or
// plugin.EntityRequest).
func compositeLitTypeName(cl *ast.CompositeLit, name string) bool {
	switch t := cl.Type.(type) {
	case *ast.Ident:
		return t.Name == name
	case *ast.SelectorExpr:
		return t.Sel.Name == name
	}
	return false
}

// forbiddenWireCompositions finds forbidden-key compositions in the body: map
// composite-literal keys (excluding EntityRequest bodies) and `x["key"] = …`
// index-assignments.
func forbiddenWireCompositions(fset *token.FileSet, path string, body *ast.BlockStmt, exempt map[ast.Node]bool, allowed map[int]bool) []violation {
	var out []violation
	record := func(lit *ast.BasicLit) {
		if lit == nil || lit.Kind != token.STRING {
			return
		}
		key, err := strconv.Unquote(lit.Value)
		if err != nil {
			return
		}
		reason, forbidden := forbiddenWireDomainKeys[key]
		if !forbidden {
			return
		}
		pos := fset.Position(lit.Pos())
		if allowed[pos.Line] {
			return
		}
		out = append(out, violation{
			file:    path,
			line:    pos.Line,
			kind:    "forbidden-host-composed-plugin-wire",
			name:    key,
			message: reason,
		})
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CompositeLit:
			if _, isMap := node.Type.(*ast.MapType); !isMap {
				return true
			}
			if exempt[node] {
				return false // plugin-owned entity schema; skip this map and its keys
			}
			for _, elt := range node.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if lit, ok := kv.Key.(*ast.BasicLit); ok {
						record(lit)
					}
				}
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if idx, ok := lhs.(*ast.IndexExpr); ok {
					if lit, ok := idx.Index.(*ast.BasicLit); ok {
						record(lit)
					}
				}
			}
		}
		return true
	})
	return out
}
