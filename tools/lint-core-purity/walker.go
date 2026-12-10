package main

// walker.go holds the generic shared declared-name walker used by multiple
// core-purity checks.

import (
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
	"strings"
)

// checkDeclaredNames is the shared name-vector walker behind the auth-leakage
// and provider/cloud boundary guards. It enforces a token matcher against
// top-level identifiers, struct field names, and JSON tag names — the leak
// vectors the string/comment semantic checks do not cover. Scope matches
// checkForbiddenIdentifiers/checkTopLevelLiterals: only file-scope type, const,
// var, and func declarations (plus the struct types they declare and their
// nested fields/tags) are inspected. Function-body locals are intentionally NOT
// flagged — a re-leak happens at a declared type/field/tag, not an ephemeral
// local. The match callback returns (term, reason, matched) and kind labels the
// emitted violation.
func checkDeclaredNames(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool, kind string, match func(string) (string, string, bool)) []violation {
	var out []violation
	report := func(pos token.Position, text string) {
		if allowed[pos.Line] {
			return
		}
		if term, reason, ok := match(text); ok {
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    kind,
				name:    term,
				message: reason,
			})
		}
	}
	// Recurse into struct types (which may be nested in a top-level type
	// declaration) to reach field names and JSON tags. ast.Inspect handles
	// the descent, so this need not be self-referential.
	inspectStructFields := func(n ast.Node) {
		ast.Inspect(n, func(node ast.Node) bool {
			st, ok := node.(*ast.StructType)
			if !ok || st.Fields == nil {
				return true
			}
			for _, field := range st.Fields.List {
				for _, name := range field.Names {
					report(fset.Position(name.Pos()), name.Name)
				}
				if field.Tag == nil {
					continue
				}
				tagText, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					continue
				}
				jsonName := strings.Split(reflect.StructTag(tagText).Get("json"), ",")[0]
				if jsonName == "" || jsonName == "-" {
					continue
				}
				report(fset.Position(field.Tag.Pos()), jsonName)
			}
			return true
		})
	}

	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			// Only the declared name; skip the body (no function-body locals).
			report(fset.Position(d.Name.Pos()), d.Name.Name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					report(fset.Position(s.Name.Pos()), s.Name.Name)
					inspectStructFields(s.Type)
				case *ast.ValueSpec:
					for _, name := range s.Names {
						report(fset.Position(name.Pos()), name.Name)
					}
					// A var may declare an anonymous struct type without an
					// initializer (var x struct{ ... }); inspect the type.
					if s.Type != nil {
						inspectStructFields(s.Type)
					}
					// A var/const may also be initialized with a struct literal.
					for _, val := range s.Values {
						inspectStructFields(val)
					}
				}
			}
		}
	}
	return out
}
