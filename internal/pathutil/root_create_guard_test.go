package pathutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var rootCreateLockSites = map[string]string{
	"internal/daemon/adhoclease/enrollmentlock/lock_unix.go":    "Provision",
	"internal/daemon/maintenance/cohort_lock_unix.go":           "lockCohortFile",
	"internal/daemon/dispatch/admissionstore/lifecycle_lock.go": "WithOccurrenceEffectLock",
	"internal/daemon/dispatch/admissionstore/provider_lock.go":  "lockRecord",
	"internal/plugin/bundled_lock.go":                           "openBundledLock",
}

type rootCreateFinding struct {
	file   string
	line   int
	reason string
}

func (f rootCreateFinding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.file, f.line, f.reason)
}

// This is conservative syntax detection, not whole-program type/alias analysis.
// Bound method values (including the helper's tested opener seam), reflection,
// and arbitrary interprocedural Root aliases are outside its boundary. Unknown
// flag construction in a direct non-os OpenFile call is a finding, not approval.
func scanRootCreates(root string, sites map[string]string) ([]rootCreateFinding, int, error) {
	for _, module := range []string{"go.mod", "core/go.mod", "sdlc-contract/go.mod"} {
		if _, err := os.Stat(filepath.Join(root, module)); err != nil {
			return nil, 0, fmt.Errorf("cannot evaluate Root create policy: %w", err)
		}
	}
	var findings []rootCreateFinding
	files := 0
	seen := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "testdata" || rel == "test/e2e" || rel == "internal/testutil") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		files++
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("cannot evaluate %s: %w", rel, err)
		}
		scan := newRootCreateScan(fset, rel, file)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			start := len(scan.findings)
			scan.visitFunction(fn)
			if sites[rel] != fn.Name.Name {
				continue
			}
			seen[rel] = true
			called := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if ok && scan.importedCall(call, "wefthq.dev/weft/internal/pathutil", "OpenOrCreateRootFile") {
					called = true
				}
				return true
			})
			if !called && len(scan.findings) == start {
				scan.add(fn.Pos(), "lock owner must call pathutil.OpenOrCreateRootFile: "+fn.Name.Name)
			}
		}
		findings = append(findings, scan.findings...)
		return nil
	})
	if err != nil {
		return nil, files, err
	}
	for path, name := range sites {
		if !seen[path] {
			findings = append(findings, rootCreateFinding{path, 1, "missing lock owner " + name})
		}
	}
	if files == 0 {
		return nil, 0, fmt.Errorf("cannot evaluate Root create policy: empty production corpus")
	}
	return findings, files, nil
}

// A bitset of possible (O_CREATE,O_EXCL) combinations, plus unknown. Joining
// prior and assigned states over-approximates conditional assignments; in
// particular flags := existing; if ... { flags |= CREATE|EXCL } remains safe.
type rootCreateFlags uint8

const (
	rootFlagsNeither rootCreateFlags = 1 << iota
	rootFlagsCreate
	rootFlagsExclusiveOnly
	rootFlagsBoth
	rootFlagsUnknown
)

// Each symbol is keyed by its declaring identifier, never by its spelling.
// Scope intervals and declaration visibility resolve uses without type checking
// or parser object resolution, including initializer and short-declaration RHSs.
type rootCreateDeclaration struct {
	key     *ast.Ident
	visible token.Pos
}

type rootCreateLexicalScope struct {
	parent *rootCreateLexicalScope
	start  token.Pos
	end    token.Pos
	names  map[string][]rootCreateDeclaration
}

type rootCreateNames struct {
	scopes      []*rootCreateLexicalScope
	definitions map[*ast.Ident]*ast.Ident
	uses        map[*ast.Ident]*ast.Ident
	specs       map[*ast.Ident]*ast.ValueSpec
	overrides   map[ast.Node]*rootCreateLexicalScope
}

func newRootCreateNames(file *ast.File) *rootCreateNames {
	r := &rootCreateNames{definitions: map[*ast.Ident]*ast.Ident{}, uses: map[*ast.Ident]*ast.Ident{}, specs: map[*ast.Ident]*ast.ValueSpec{}, overrides: map[ast.Node]*rootCreateLexicalScope{}}
	global := r.scope(nil, file)
	// Package declarations are visible throughout the file, including forward
	// references. Imports stay separate so only unshadowed aliases qualify.
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				r.declare(global, d.Name, file.Pos(), nil)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch value := spec.(type) {
				case *ast.ValueSpec:
					for _, name := range value.Names {
						r.declare(global, name, file.Pos(), value)
					}
				case *ast.TypeSpec:
					r.declare(global, value.Name, file.Pos(), nil)
				}
			}
		}
	}
	ast.Walk(rootCreateScopeVisitor{names: r, scope: global}, file)
	return r
}

func (r *rootCreateNames) scope(parent *rootCreateLexicalScope, node ast.Node) *rootCreateLexicalScope {
	scope := &rootCreateLexicalScope{parent: parent, start: node.Pos(), end: node.End(), names: map[string][]rootCreateDeclaration{}}
	r.scopes = append(r.scopes, scope)
	return scope
}

func (r *rootCreateNames) declare(scope *rootCreateLexicalScope, name *ast.Ident, visible token.Pos, spec *ast.ValueSpec) {
	if _, defined := r.definitions[name]; defined {
		return
	}
	if name.Name == "_" {
		r.definitions[name] = nil
		return
	}
	r.definitions[name] = name
	scope.names[name.Name] = append(scope.names[name.Name], rootCreateDeclaration{name, visible})
	if spec != nil {
		r.specs[name] = spec
	}
}

func (s *rootCreateLexicalScope) lookup(name string, pos token.Pos) *ast.Ident {
	var key *ast.Ident
	var latest token.Pos
	for _, decl := range s.names[name] {
		if decl.visible <= pos && decl.visible >= latest {
			key, latest = decl.key, decl.visible
		}
	}
	return key
}

func (r *rootCreateNames) binding(id *ast.Ident) *ast.Ident {
	if key, declaration := r.definitions[id]; declaration {
		return key
	}
	if key, resolved := r.uses[id]; resolved {
		return key
	}
	// Scopes are recorded in preorder: the last containing interval is the
	// innermost one. Visibility prevents declarations capturing their own RHS.
	for i := len(r.scopes) - 1; i >= 0; i-- {
		scope := r.scopes[i]
		if id.Pos() < scope.start || id.Pos() >= scope.end {
			continue
		}
		for ; scope != nil; scope = scope.parent {
			if key := scope.lookup(id.Name, id.Pos()); key != nil {
				r.uses[id] = key
				return key
			}
		}
		break
	}
	r.uses[id] = nil
	return nil
}

type rootCreateScopeVisitor struct {
	names        *rootCreateNames
	scope        *rootCreateLexicalScope
	functionBody *ast.BlockStmt
}

func (v rootCreateScopeVisitor) fields(fields *ast.FieldList, visible token.Pos) {
	if fields != nil {
		for _, field := range fields.List {
			for _, name := range field.Names {
				v.names.declare(v.scope, name, visible, nil)
			}
		}
	}
}

func (v rootCreateScopeVisitor) Visit(n ast.Node) ast.Visitor {
	override := v.names.overrides[n]
	if override != nil {
		v.scope = override
	}
	switch node := n.(type) {
	case nil:
		return nil
	case *ast.FuncDecl:
		v.scope = v.names.scope(v.scope, node)
		v.functionBody = node.Body
		visible := node.End()
		if node.Body != nil {
			visible = node.Body.Pos()
		}
		v.fields(node.Recv, visible)
		if node.Recv != nil && len(node.Recv.List) != 0 {
			typ := node.Recv.List[0].Type
			if ptr, ok := typ.(*ast.StarExpr); ok {
				typ = ptr.X
			}
			var parameters []ast.Expr
			switch typ := typ.(type) {
			case *ast.IndexExpr:
				parameters = []ast.Expr{typ.Index}
			case *ast.IndexListExpr:
				parameters = typ.Indices
			}
			for _, parameter := range parameters {
				if id, ok := parameter.(*ast.Ident); ok {
					v.names.declare(v.scope, id, node.Pos(), nil)
				}
			}
		}
		v.fields(node.Type.TypeParams, node.Type.Pos())
		v.fields(node.Type.Params, visible)
		v.fields(node.Type.Results, visible)
	case *ast.FuncLit:
		v.scope = v.names.scope(v.scope, node)
		v.functionBody = node.Body
		v.fields(node.Type.Params, node.Body.Pos())
		v.fields(node.Type.Results, node.Body.Pos())
	case *ast.BlockStmt:
		if node != v.functionBody && override == nil {
			v.scope = v.names.scope(v.scope, node)
		}
		v.functionBody = nil
	case *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.SelectStmt, *ast.CaseClause, *ast.CommClause:
		v.scope = v.names.scope(v.scope, n)
	case *ast.TypeSwitchStmt:
		v.scope = v.names.scope(v.scope, node)
		// The guard declaration shadows an initializer with the same name.
		guard := v.names.scope(v.scope, node)
		v.names.overrides[node.Assign] = guard
		if node.Body != nil {
			v.names.overrides[node.Body] = guard
		}
	case *ast.RangeStmt:
		v.scope = v.names.scope(v.scope, node)
		if node.Tok == token.DEFINE {
			for _, expr := range []ast.Expr{node.Key, node.Value} {
				if id, ok := expr.(*ast.Ident); ok {
					v.names.declare(v.scope, id, node.Body.Pos(), nil)
				}
			}
		}
	case *ast.TypeSpec:
		v.names.declare(v.scope, node.Name, node.Name.Pos(), nil)
		if node.TypeParams != nil {
			v.scope = v.names.scope(v.scope, node)
			v.fields(node.TypeParams, node.TypeParams.Pos())
		}
	case *ast.ValueSpec:
		for _, name := range node.Names {
			v.names.declare(v.scope, name, node.End(), node)
		}
	case *ast.AssignStmt:
		if node.Tok == token.DEFINE {
			for _, lhs := range node.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					if key := v.scope.lookup(id.Name, node.Pos()); key != nil {
						v.names.definitions[id] = key
					} else {
						v.names.declare(v.scope, id, node.End(), nil)
					}
				}
			}
		}
	case *ast.Field:
		// Struct fields have declaration identities but do not introduce local
		// names; function parameters were already declared in their body scope.
		for _, name := range node.Names {
			if _, defined := v.names.definitions[name]; !defined && name.Name != "_" {
				v.names.definitions[name] = name
			}
		}
	}
	return v
}

type rootCreateScan struct {
	fset       *token.FileSet
	path       string
	imports    map[string]string
	names      *rootCreateNames
	flags      map[*ast.Ident]rootCreateFlags
	roots      map[*ast.Ident]bool
	rootFields map[string]bool
	findings   []rootCreateFinding
}

func newRootCreateScan(fset *token.FileSet, path string, file *ast.File) *rootCreateScan {
	s := &rootCreateScan{fset: fset, path: path, names: newRootCreateNames(file), imports: map[string]string{}, flags: map[*ast.Ident]rootCreateFlags{}, roots: map[*ast.Ident]bool{}, rootFields: map[string]bool{"Root": true}}
	for _, imp := range file.Imports {
		value, _ := strconv.Unquote(imp.Path.Value)
		alias := filepath.Base(value)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		s.imports[alias] = value
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if field, ok := n.(*ast.Field); ok && s.rootType(field.Type) {
			for _, name := range field.Names {
				s.rootFields[name.Name] = true
				if key := s.names.binding(name); key != nil {
					s.roots[key] = true
				}
			}
		}
		return true
	})
	// Check package-level creating initializers as well as function bodies.
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok {
			ast.Inspect(gen, s.visit)
		}
	}
	return s
}

func (s *rootCreateScan) add(pos token.Pos, reason string) {
	s.findings = append(s.findings, rootCreateFinding{s.path, s.fset.Position(pos).Line, reason})
}

func (s *rootCreateScan) visitFunction(fn *ast.FuncDecl) {
	ast.Inspect(fn.Body, s.visit)
}

func (s *rootCreateScan) visit(n ast.Node) bool {
	switch node := n.(type) {
	case *ast.ValueSpec:
		for i, name := range node.Names {
			key := s.names.binding(name)
			if key == nil {
				continue
			}
			value := rootFlagsNeither
			if i < len(node.Values) {
				value = s.evalFlags(node.Values[i], map[*ast.Ident]bool{})
			}
			s.flags[key] = value
			if s.rootType(node.Type) {
				s.roots[key] = true
			}
		}
	case *ast.AssignStmt:
		for i, lhs := range node.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			key := s.names.binding(id)
			if key == nil {
				continue
			}
			value := rootFlagsUnknown
			if i < len(node.Rhs) {
				value = s.evalFlags(node.Rhs[i], map[*ast.Ident]bool{})
				if s.rootExpr(node.Rhs[i]) {
					s.roots[key] = true
				}
			}
			if i == 0 && len(node.Rhs) == 1 {
				if call, ok := node.Rhs[0].(*ast.CallExpr); ok && s.importedCall(call, "os", "OpenRoot") {
					s.roots[key] = true
				}
			}
			previous, found := s.flags[key]
			if node.Tok == token.OR_ASSIGN {
				value = combineRootFlags(previous, value)
			} else if node.Tok != token.DEFINE && node.Tok != token.ASSIGN {
				value = rootFlagsUnknown
			}
			if node.Tok != token.DEFINE && found {
				value |= previous
			}
			s.flags[key] = value
		}
	case *ast.ForStmt, *ast.RangeStmt:
		// A loop can carry mutations back to a call preceding that mutation.
		// Refuse those outer variables rather than pretending lexical order is flow.
		ast.Inspect(n, func(child ast.Node) bool {
			if assignment, ok := child.(*ast.AssignStmt); ok && assignment.Tok != token.DEFINE {
				for _, lhs := range assignment.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						if key := s.names.binding(id); key != nil {
							s.flags[key] = rootFlagsUnknown
						}
					}
				}
			}
			return true
		})
	case *ast.CallExpr:
		sel, ok := node.Fun.(*ast.SelectorExpr)
		if !ok || s.importedCall(node, "os", sel.Sel.Name) {
			return true
		}
		if sel.Sel.Name == "Create" && (s.rootExpr(sel.X) || s.rootType(sel.X)) {
			s.add(node.Pos(), "Root.Create is non-exclusive; use pathutil.OpenOrCreateRootFile")
		}
		if sel.Sel.Name != "OpenFile" {
			return true
		}
		flagIndex := 1
		if s.rootType(sel.X) { // (*os.Root).OpenFile(root, name, flags, perm)
			flagIndex++
		}
		if len(node.Args) <= flagIndex {
			s.add(node.Pos(), "cannot prove non-os OpenFile flags")
			return true
		}
		flags := s.evalFlags(node.Args[flagIndex], map[*ast.Ident]bool{})
		if flags&rootFlagsUnknown != 0 {
			s.add(node.Pos(), "unsupported non-os OpenFile flag construction; cannot prove exclusive creation")
		} else if flags&rootFlagsCreate != 0 {
			s.add(node.Pos(), "raw non-exclusive Root OpenFile; use pathutil.OpenOrCreateRootFile")
		}
	}
	return true
}

func (s *rootCreateScan) importedCall(call *ast.CallExpr, pkg, name string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && s.imports[id.Name] == pkg && s.names.binding(id) == nil
}

func (s *rootCreateScan) rootType(expr ast.Expr) bool {
	if paren, ok := expr.(*ast.ParenExpr); ok {
		return s.rootType(paren.X)
	}
	if ptr, ok := expr.(*ast.StarExpr); ok {
		return s.rootType(ptr.X)
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Root" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && s.imports[id.Name] == "os" && s.names.binding(id) == nil
}

func (s *rootCreateScan) rootExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return s.rootExpr(e.X)
	case *ast.Ident:
		key := s.names.binding(e)
		return key != nil && s.roots[key]
	case *ast.SelectorExpr:
		return s.rootFields[e.Sel.Name]
	}
	return false
}

func (s *rootCreateScan) evalFlags(expr ast.Expr, visiting map[*ast.Ident]bool) rootCreateFlags {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return s.evalFlags(e.X, visiting)
	case *ast.BasicLit:
		if e.Kind == token.INT && e.Value == "0" {
			return rootFlagsNeither
		}
	case *ast.SelectorExpr:
		id, ok := e.X.(*ast.Ident)
		if !ok || s.names.binding(id) != nil {
			break
		}
		pkg := s.imports[id.Name]
		if pkg != "os" && pkg != "syscall" && pkg != "golang.org/x/sys/unix" {
			break
		}
		switch e.Sel.Name {
		case "O_CREATE", "O_CREAT":
			return rootFlagsCreate
		case "O_EXCL":
			return rootFlagsExclusiveOnly
		case "O_RDONLY", "O_WRONLY", "O_RDWR", "O_APPEND", "O_TRUNC", "O_SYNC", "O_NONBLOCK", "O_CLOEXEC", "O_NOFOLLOW":
			return rootFlagsNeither
		}
	case *ast.BinaryExpr:
		if e.Op == token.OR {
			return combineRootFlags(s.evalFlags(e.X, visiting), s.evalFlags(e.Y, visiting))
		}
	case *ast.Ident:
		key := s.names.binding(e)
		if key == nil || visiting[key] {
			break
		}
		if value, ok := s.flags[key]; ok {
			return value
		}
		if spec, ok := s.names.specs[key]; ok {
			visiting[key] = true
			defer delete(visiting, key)
			for i, name := range spec.Names {
				if name == key && i < len(spec.Values) {
					return s.evalFlags(spec.Values[i], visiting)
				}
			}
		}
	}
	return rootFlagsUnknown
}

func combineRootFlags(a, b rootCreateFlags) rootCreateFlags {
	if a == 0 || b == 0 || (a|b)&rootFlagsUnknown != 0 {
		return rootFlagsUnknown
	}
	var result rootCreateFlags
	for i := range 4 {
		for j := range 4 {
			if a&(1<<i) != 0 && b&(1<<j) != 0 {
				result |= 1 << (i | j)
			}
		}
	}
	return result
}

func TestRootCreateOwnership(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	findings, files, err := scanRootCreates(root, rootCreateLockSites)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanned %d production Go files across the workspace", files)
	for _, finding := range findings {
		t.Error(finding.String())
	}
}
