package jsonstrict

import (
	"reflect"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var fieldCache sync.Map

type field struct {
	name   string
	typ    reflect.Type
	depth  int
	tagged bool
}
type embeddedType struct {
	typ       reflect.Type
	depth     int
	ancestors map[reflect.Type]bool
}

// fieldsFor mirrors encoding/json's field promotion and dominance rules. It
// caches immutable metadata; recursive field shapes are resolved during Decode.
func fieldsFor(t reflect.Type) map[string]reflect.Type {
	if cached, ok := fieldCache.Load(t); ok {
		return cached.(map[string]reflect.Type)
	}
	var candidates []field
	queue := []embeddedType{{typ: t, ancestors: map[reflect.Type]bool{t: true}}}
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		for i := 0; i < item.typ.NumField(); i++ {
			f := item.typ.Field(i)
			if f.Anonymous {
				visibleType := f.Type
				if visibleType.Kind() == reflect.Pointer {
					visibleType = visibleType.Elem()
				}
				if f.PkgPath != "" && visibleType.Kind() != reflect.Struct {
					continue
				}
			} else if f.PkgPath != "" {
				continue
			}
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name := jsonTagName(tag)
			ft := f.Type
			if ft.Name() == "" && ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if name != "" || !f.Anonymous || ft.Kind() != reflect.Struct {
				tagged := name != ""
				if name == "" {
					name = f.Name
				}
				candidates = append(candidates, field{name, f.Type, item.depth, tagged})
				continue
			}
			if !item.ancestors[ft] {
				ancestors := make(map[reflect.Type]bool, len(item.ancestors)+1)
				for k, v := range item.ancestors {
					ancestors[k] = v
				}
				ancestors[ft] = true
				queue = append(queue, embeddedType{ft, item.depth + 1, ancestors})
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.name != b.name {
			return a.name < b.name
		}
		if a.depth != b.depth {
			return a.depth < b.depth
		}
		return a.tagged && !b.tagged
	})
	result := map[string]reflect.Type{}
	for i := 0; i < len(candidates); {
		j := i + 1
		for j < len(candidates) && candidates[j].name == candidates[i].name {
			j++
		}
		a := candidates[i]
		if j == i+1 || candidates[i+1].depth != a.depth || candidates[i+1].tagged != a.tagged {
			result[a.name] = a.typ
		}
		i = j
	}
	actual, _ := fieldCache.LoadOrStore(t, result)
	return actual.(map[string]reflect.Type)
}

// jsonTagName follows Go 1.27.3 src/encoding/json/v2/fields.go:
// parseFieldOptions, consumeTagOption and isLetterOrDigit. The encoding/json
// wrapper uses this parser via src/encoding/json/v2_encode.go:Marshal.
// Reserved quotes, backticks and backslashes trigger identifier-prefix parsing;
// other names are accepted, with invalid UTF-8 replaced one rune at a time.
func jsonTagName(tag string) string {
	name, _, _ := strings.Cut(tag, ",")
	if strings.ContainsAny(name, "\\'\"`") {
		first, _ := utf8.DecodeRuneInString(name)
		if first != '_' && !unicode.IsLetter(first) {
			return ""
		}
		rest := strings.TrimLeftFunc(name, func(r rune) bool {
			return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
		})
		name = name[:len(name)-len(rest)]
	}
	if !utf8.ValidString(name) {
		name = string([]rune(name))
	}
	return name
}
