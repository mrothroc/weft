// Package paramcontract derives the JSON inputs read by registered handlers.
// It checks boundary consumption, not persistence or all possible control paths.
package paramcontract

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

type source struct {
	files    []*ast.File
	funcs    map[string]*ast.FuncDecl
	closures map[string]*ast.FuncLit
}

type value struct {
	path string
	typ  reflect.Type
}

// Analyze follows typed registrations, request field reads, local aliases, and
// request methods. Whole nested values forwarded to a service consume their
// declared leaves; merely testing an object for nil does not consume its leaves.
func Analyze(dir string, types map[string]reflect.Type) (map[string]map[string]bool, error) {
	s := source{funcs: map[string]*ast.FuncDecl{}, closures: map[string]*ast.FuncLit{}}
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if e != nil {
			return nil, e
		}
		s.files = append(s.files, f)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				s.funcs[fn.Name.Name] = fn
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok && len(a.Lhs) == 1 && len(a.Rhs) == 1 {
				id, ok := a.Lhs[0].(*ast.Ident)
				lit, yes := a.Rhs[0].(*ast.FuncLit)
				if ok && yes {
					s.closures[id.Name] = lit
				}
			}
			return true
		})
	}
	out := map[string]map[string]bool{}
	var failure error
	for _, f := range s.files {
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || id.Name != "registerHandler" || len(call.Args) < 5 {
				return true
			}
			tool := literal(call.Args[1])
			actions := []string{literal(call.Args[2])}
			if actions[0] == "" {
				// A local registration closure binds the action argument at each call site.
				for name, closure := range s.closures {
					if closure.Pos() < call.Pos() && closure.End() > call.End() {
						actions = nil
						ast.Inspect(f, func(n ast.Node) bool {
							if c, ok := n.(*ast.CallExpr); ok && len(c.Args) > 0 {
								if i, ok := c.Fun.(*ast.Ident); ok && i.Name == name {
									if a := literal(c.Args[0]); a != "" {
										actions = append(actions, a)
									}
								}
							}
							return true
						})
					}
				}
			}
			body, params := s.body(call.Args[4])
			if body == nil {
				failure = fmt.Errorf("unresolved handler %s", tool)
				return true
			}
			for _, action := range actions {
				key := tool + "." + action
				typ, ok := types[key]
				if !ok {
					failure = fmt.Errorf("registration %s lacks runtime decode type", key)
					continue
				}
				used := map[string]bool{"action": true}
				env := map[string]value{}
				if len(params.List) > 1 && len(params.List[1].Names) > 0 {
					env[params.List[1].Names[0].Name] = value{"", typ}
				} else {
					failure = fmt.Errorf("unsupported handler signature %s", key)
					continue
				}
				s.walk(body, env, used, 0)
				out[key] = used
			}
			return true
		})
	}
	if failure != nil {
		return nil, failure
	}
	return out, nil
}

func literal(e ast.Expr) string {
	if l, ok := e.(*ast.BasicLit); ok && l.Kind == token.STRING {
		v, _ := strconv.Unquote(l.Value)
		return v
	}
	return ""
}
func (s *source) body(e ast.Expr) (*ast.BlockStmt, *ast.FieldList) {
	switch x := e.(type) {
	case *ast.FuncLit:
		return x.Body, x.Type.Params
	case *ast.Ident:
		if f := s.closures[x.Name]; f != nil {
			return f.Body, f.Type.Params
		}
		if f := s.funcs[x.Name]; f != nil {
			return f.Body, f.Type.Params
		}
	case *ast.SelectorExpr:
		if f := s.funcs[x.Sel.Name]; f != nil {
			return f.Body, f.Type.Params
		}
	}
	return nil, nil
}

// opaque reports whether t is a struct this walk cannot descend into, because
// it exposes no exported JSON-tagged fields. time.Time is the motivating case:
// wall/ext/loc are unexported, so descending marks nothing and the parameter
// silently reads as unconsumed. Such a struct is a LEAF VALUE, not a container.
func opaque(t reflect.Type) bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	for _, f := range reflect.VisibleFields(t) {
		if name := strings.Split(f.Tag.Get("json"), ",")[0]; name != "" && name != "-" {
			return false
		}
	}
	return true
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}
func resolve(e ast.Expr, env map[string]value) (value, bool) {
	switch x := e.(type) {
	case *ast.Ident:
		v, ok := env[x.Name]
		return v, ok
	case *ast.StarExpr:
		return resolve(x.X, env)
	case *ast.UnaryExpr:
		return resolve(x.X, env)
	case *ast.SelectorExpr:
		v, ok := resolve(x.X, env)
		if !ok || deref(v.typ).Kind() != reflect.Struct {
			return value{}, false
		}
		f, ok := deref(v.typ).FieldByName(x.Sel.Name)
		if !ok {
			return value{}, false
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" {
			return value{}, false
		}
		if name == "" {
			if f.Anonymous {
				name = ""
			} else {
				name = f.Name
			}
		}
		path := v.path
		if name != "" {
			if path != "" {
				path += "."
			}
			path += name
		}
		return value{path, f.Type}, true
	}
	return value{}, false
}

// leaves marks every schema path a resolved value contributes. It reports
// whether it contributed anything, which is what lets an OPAQUE STRUCT be
// recognised as a leaf value rather than silently swallowing the parameter.
//
// The motivating case is time.Time: its only fields (wall, ext, loc) are
// unexported, so they carry no JSON tag and every one is skipped. A walker that
// marks a path only for non-struct kinds therefore descends into time.Time,
// marks nothing, and reports a parameter that IS consumed at the call site as
// unconsumed - which lands it in Baseline as an amnesty for a defect that does
// not exist. Any struct with no exported JSON-tagged fields has this shape.
func leaves(v value, used map[string]bool, depth int) bool {
	t := deref(v.typ)
	if t.Kind() != reflect.Struct || depth > 12 {
		if v.path == "" {
			return false
		}
		used[v.path] = true
		return true
	}
	contributed := false
	for _, f := range reflect.VisibleFields(t) {
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		path := name
		if v.path != "" {
			path = v.path + "." + name
		}
		if leaves(value{path, f.Type}, used, depth+1) {
			contributed = true
		}
	}
	// Opaque to this walk: treat the struct itself as the leaf. Never invent
	// child paths named after internals the schema does not advertise.
	if !contributed && v.path != "" {
		used[v.path] = true
		return true
	}
	return contributed
}
func (s *source) walk(body ast.Node, env map[string]value, used map[string]bool, depth int) {
	if depth > 12 {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ReturnStmt:
			for _, result := range x.Results {
				if v, ok := resolve(result, env); ok {
					leaves(v, used, 0)
				}
			}
		case *ast.AssignStmt:
			for i, r := range x.Rhs {
				if i < len(x.Lhs) {
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						if v, yes := resolve(r, env); yes {
							env[id.Name] = v
						}
					}
				}
			}
		case *ast.SelectorExpr:
			// A walkable struct is deliberately NOT marked here: req.Nested must
			// defer to the more specific n.Title. An OPAQUE struct has no more
			// specific selector to defer to, so it must be marked or it is lost.
			if v, ok := resolve(x, env); ok {
				if t := deref(v.typ); t.Kind() != reflect.Struct || opaque(t) {
					leaves(v, used, 0)
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if v, yes := resolve(sel.X, env); yes {
					if fn := s.funcs[sel.Sel.Name]; fn != nil && fn.Recv != nil && len(fn.Recv.List[0].Names) > 0 {
						sub := map[string]value{fn.Recv.List[0].Names[0].Name: v}
						s.walk(fn.Body, sub, used, depth+1)
					}
				}
			}
			b, p := s.body(x.Fun)
			for i, arg := range x.Args {
				v, ok := resolve(arg, env)
				if !ok {
					continue
				}
				if b != nil && i < len(p.List) && len(p.List[i].Names) > 0 {
					s.walk(b, map[string]value{p.List[i].Names[0].Name: v}, used, depth+1)
				} else {
					leaves(v, used, 0)
				}
			}
		}
		return true
	})
}
