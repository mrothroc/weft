package main

import (
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
	"strings"
)

func checkJSONTagsAgainst(fset *token.FileSet, f *ast.File, path string, allowed map[int]bool, forbidden map[string]string, kind string) []violation {
	var out []violation
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok || st.Fields == nil {
			return true
		}
		for _, field := range st.Fields.List {
			if field.Tag == nil {
				continue
			}
			pos := fset.Position(field.Tag.Pos())
			if allowed[pos.Line] {
				continue
			}
			tagText, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				continue
			}
			jsonTag := reflect.StructTag(tagText).Get("json")
			name := strings.Split(jsonTag, ",")[0]
			if name == "" || name == "-" {
				continue
			}
			reason, blocked := forbidden[name]
			if !blocked {
				continue
			}
			out = append(out, violation{
				file:    path,
				line:    pos.Line,
				kind:    kind,
				name:    name,
				message: reason,
			})
		}
		return true
	})
	return out
}
