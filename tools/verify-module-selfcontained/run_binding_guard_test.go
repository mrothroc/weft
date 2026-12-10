package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// This workspace-wide guard uses the standard-library type checker and the
// toolchain's package/export metadata; no go/packages dependency is required.
// Like the module verifier, its scope comes from go.work rather than a list of
// directories. Test variants are included; generated test-main packages are not.
func TestNoStructEqualityOnRunBindings(t *testing.T) {
	started := time.Now()
	work, err := findGoWork(".")
	if err != nil {
		t.Fatal(err)
	}
	modules, err := readModules(work)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(work)
	args := []string{"list", "-deps", "-test", "-export", "-json"}
	for _, module := range modules {
		args = append(args, filepath.Join(module.dir, "..."))
	}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = root
	// Bind the discovered workspace even when an outer verifier sets GOWORK=off.
	cmd.Env = os.Environ()
	for i, value := range cmd.Env {
		if strings.HasPrefix(value, "GOWORK=") {
			cmd.Env[i] = "GOWORK=" + work
		}
	}
	if !hasWorkEnv(cmd.Env) {
		cmd.Env = append(cmd.Env, "GOWORK="+work)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("load workspace packages: %v\n%s", err, stderr.String())
	}
	var packages []bindingGuardPackage
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var pkg bindingGuardPackage
		err := decoder.Decode(&pkg)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		packages = append(packages, pkg)
	}
	if len(packages) == 0 {
		t.Fatal("loaded zero packages")
	}
	exports := make(map[string]string)
	for _, pkg := range packages {
		exports[pkg.ImportPath] = pkg.Export
	}
	fset := token.NewFileSet()
	gc := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		file := exports[path]
		if file == "" {
			return nil, fmt.Errorf("missing export data for %s", path)
		}
		return os.Open(file)
	})
	bindingGuardSyntheticControl(t, fset, gc)
	scanned := 0
	foundRun := false
	problems := make(map[string]bool)
	mapKeys := make(map[string]bool)
	for _, pkg := range packages {
		if !bindingGuardInWorkspace(pkg.Dir, modules) || strings.HasSuffix(pkg.ImportPath, ".test") {
			continue
		}
		files := make([]*ast.File, 0, len(pkg.GoFiles)+len(pkg.CgoFiles))
		for _, name := range append(append([]string{}, pkg.GoFiles...), pkg.CgoFiles...) {
			if !filepath.IsAbs(name) {
				name = filepath.Join(pkg.Dir, name)
			}
			file, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		if len(files) == 0 {
			// go list emits an empty production entry for test-only packages;
			// their populated test variant is checked separately.
			continue
		}
		info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
		config := types.Config{Importer: bindingGuardImporter{gc: gc, remap: pkg.ImportMap}}
		checked, err := config.Check(bindingGuardCanonicalPath(pkg.ImportPath), fset, files, info)
		if err != nil {
			t.Fatalf("type-check %s: %v", pkg.ImportPath, err)
		}
		scanned++
		if checked.Path() == "wefthq.dev/weft/core/executor" {
			if object, ok := checked.Scope().Lookup("RunBinding").(*types.TypeName); ok {
				_, foundRun = object.Type().Underlying().(*types.Struct)
			}
		}
		for _, file := range files {
			ast.Inspect(file, func(node ast.Node) bool {
				if expression, ok := node.(ast.Expr); ok {
					if typ := info.TypeOf(expression); typ != nil {
						if mapping, ok := typ.Underlying().(*types.Map); ok && bindingGuardIdentity(mapping.Key()) {
							mapKeys[types.TypeString(mapping.Key(), func(p *types.Package) string { return bindingGuardCanonicalPath(p.Path()) })] = true
						}
					}
				}
				return true
			})
			for _, problem := range bindingEqualityProblems(fset, file, info) {
				problems[problem] = true
			}
		}
	}
	// A floor, plus a seed check, refuses an accidentally narrowed/vacuous scan.
	if scanned < 100 {
		t.Fatalf("degenerate scan: %d workspace package variants; require at least 100", scanned)
	}
	if !foundRun {
		t.Fatal("scan never found executor.RunBinding")
	}
	for _, key := range sortedBindingGuardKeys(mapKeys) {
		t.Logf("identity map-key inventory: %s", key)
	}
	ordered := make([]string, 0, len(problems))
	for problem := range problems {
		ordered = append(ordered, problem)
	}
	sort.Strings(ordered)
	for _, problem := range ordered {
		t.Error(problem)
	}
	t.Logf("scanned %d workspace package variants across %d modules in %s", scanned, len(modules), time.Since(started))
}

func hasWorkEnv(env []string) bool {
	for _, value := range env {
		if strings.HasPrefix(value, "GOWORK=") {
			return true
		}
	}
	return false
}

type bindingGuardPackage struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	CgoFiles   []string
	Export     string
	ImportMap  map[string]string
}

type bindingGuardImporter struct {
	gc    types.Importer
	remap map[string]string
}

func (i bindingGuardImporter) Import(path string) (*types.Package, error) {
	if mapped := i.remap[path]; mapped != "" {
		path = mapped
	}
	return i.gc.Import(path)
}
func bindingGuardInWorkspace(dir string, modules []module) bool {
	for _, module := range modules {
		relative, err := filepath.Rel(module.dir, dir)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

type bindingIdentityShape struct{ run, lease, clock bool }

func bindingShape(typ types.Type, seen map[types.Type]bool) bindingIdentityShape {
	typ = types.Unalias(typ)
	if seen[typ] {
		return bindingIdentityShape{}
	}
	seen[typ] = true
	if named, ok := typ.(*types.Named); ok {
		obj := named.Obj()
		if obj.Pkg() != nil {
			switch bindingGuardCanonicalPath(obj.Pkg().Path()) + "." + obj.Name() {
			case "wefthq.dev/weft/core/executor.RunBinding", "wefthq.dev/weft/core/executor.LeaseBinding":
				return bindingIdentityShape{run: true}
			case "wefthq.dev/weft/core/executor.LeaseRef":
				return bindingIdentityShape{lease: true}
			case "time.Time":
				return bindingIdentityShape{clock: true}
			}
		}
	}
	shape := bindingIdentityShape{}
	switch value := typ.Underlying().(type) {
	case *types.Struct:
		for n := 0; n < value.NumFields(); n++ {
			field := bindingShape(value.Field(n).Type(), seen)
			shape.run = shape.run || field.run
			shape.lease = shape.lease || field.lease
			shape.clock = shape.clock || field.clock
		}
	case *types.Array:
		return bindingShape(value.Elem(), seen)
	}
	// Pointers/interfaces do not contain identity by value.
	return shape
}
func bindingEqualityProblems(fset *token.FileSet, file *ast.File, info *types.Info) []string {
	var problems []string
	deepAliases := bindingDeepEqualAliases(file, info)
	seenProblems := make(map[string]bool)
	add := func(node ast.Node, operation string, typ types.Type) {
		position := fset.Position(node.Pos())
		problem := fmt.Sprintf("%s:%d: %s applied to %s; use identity Equal or canonical map keys", position.Filename, position.Line, operation, types.TypeString(typ, nil))
		if !seenProblems[problem] {
			problems = append(problems, problem)
			seenProblems[problem] = true
		}
	}
	// Reflection is checked even inside the trusted equality implementations.
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && bindingDeepEqualFunction(call.Fun, info, deepAliases) {
			for _, operand := range call.Args {
				if typ := bindingDeepEqualOperandType(operand, info); typ != nil && bindingDeepIdentity(typ, make(map[types.Type]bool)) {
					add(call, "reflect.DeepEqual", typ)
					break
				}
			}
		}
		return true
	})

	ast.Inspect(file, func(node ast.Node) bool {
		if fn, ok := node.(*ast.FuncDecl); ok && fn.Name.Name == "Equal" {
			if obj, ok := info.Defs[fn.Name].(*types.Func); ok {
				signature, ok := obj.Type().(*types.Signature)
				if ok && signature.Recv() != nil {
					receiver := types.Unalias(signature.Recv().Type())
					if pointer, ok := receiver.(*types.Pointer); ok {
						receiver = pointer.Elem()
					}
					named, ok := receiver.(*types.Named)
					if ok && named.Obj().Pkg() != nil && bindingGuardCanonicalPath(named.Obj().Pkg().Path()) == "wefthq.dev/weft/core/executor" && (named.Obj().Name() == "RunBinding" || named.Obj().Name() == "LeaseBinding") {
						return false
					}
				}
			}
		}
		if statement, ok := node.(*ast.SwitchStmt); ok && statement.Tag != nil {
			if typ := info.TypeOf(statement.Tag); typ != nil && bindingGuardIdentity(typ) {
				add(statement, "switch tag", typ)
			}
		}
		if expression, ok := node.(ast.Expr); ok {
			if typ := info.TypeOf(expression); typ != nil {
				if mapping, ok := typ.Underlying().(*types.Map); ok && bindingGuardIdentity(mapping.Key()) && !bindingGuardMutationKey(mapping.Key()) {
					add(expression, "map key", mapping.Key())
				}
			}
		}
		if literal, ok := node.(*ast.CompositeLit); ok && bindingGuardMutationKey(info.TypeOf(literal)) {
			var binding ast.Expr
			for index, element := range literal.Elts {
				if keyed, ok := element.(*ast.KeyValueExpr); ok {
					if name, ok := keyed.Key.(*ast.Ident); ok && name.Name == "binding" {
						binding = keyed.Value
					}
				} else if index == 1 {
					binding = element
				}
			}
			if !bindingGuardCanonicalCall(binding, info) {
				add(literal, "non-canonical identity map-key construction", info.TypeOf(literal))
			}
		}

		binary, ok := node.(*ast.BinaryExpr)
		if !ok || (binary.Op != token.EQL && binary.Op != token.NEQ) {
			return true
		}
		for _, operand := range []ast.Expr{binary.X, binary.Y} {
			typ := info.TypeOf(operand)
			if typ == nil {
				continue
			}
			if bindingGuardIdentity(typ) {
				add(binary, binary.Op.String(), typ)
				break
			}
		}
		return true
	})
	return problems
}

// Exercise aliases, renamed types, selectors, transitive value fields and the
// LeaseRef/time.Time reconstruction rule in a real temporary source file.
func bindingGuardSyntheticControl(t *testing.T, fset *token.FileSet, imports types.Importer) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "binding_comparison.go")
	source := `package synthetic
import (
 "time"
 "wefthq.dev/weft/core/executor"
)
type Alias = executor.RunBinding
type Renamed executor.RunBinding
type Wrapper struct { Value Alias }
type Nested struct { Value [1]executor.LeaseBinding }
type Rebuilt struct { Ref executor.LeaseRef; Clock struct { At time.Time } }
func forbidden(a Alias, b Renamed, c Wrapper, d Nested, e Rebuilt) {
 _ = a == Alias{}
 _ = b != b
 _ = c.Value == c.Value
 _ = c == c
 _ = d == d
 _ = e == e
}
func (w Wrapper) Equal(other Wrapper) bool { return w == other }
func allowed(a, b executor.LeaseRef, p, q *executor.RunBinding) bool { return a == b && p == q }
func mapAndSwitch(a Alias, c Wrapper) {
 _ = map[Alias]bool{a:true}
 _ = make(map[Wrapper]bool)
 _ = make(map[[1]Alias]bool)
 switch c { case Wrapper{}: }
}
func arrayComparisons(a [2]executor.RunBinding, b [2]Wrapper) {
 _ = a == a
 _ = b != b
}
`
	if err := os.WriteFile(name, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
	config := types.Config{Importer: imports}
	if _, err := config.Check("synthetic", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	problems := bindingEqualityProblems(fset, file, info)
	if len(problems) != 13 {
		t.Fatalf("synthetic control: expected thirteen forbidden comparisons/map keys/switch tags and allowed plain references/pointers, got %v", problems)
	}
	for _, line := range []int{12, 13, 14, 15, 16, 17, 19, 22, 23, 24, 25, 28, 29} {
		if !strings.Contains(strings.Join(problems, "\n"), fmt.Sprintf("%s:%d:", name, line)) {
			t.Fatalf("synthetic comparison at line %d escaped: %v", line, problems)
		}
	}
	for _, problem := range problems {
		t.Logf("positive control detected: %s", problem)
	}
}

// go list labels internal/external test variants with a bracketed test ID;
// their language-level package path is the portion before that label.
func bindingGuardCanonicalPath(path string) string {
	if before, _, found := strings.Cut(path, " ["); found {
		return before
	}
	return path
}

func bindingGuardIdentity(typ types.Type) bool {
	if typ == nil {
		return false
	}
	// Arrays also contain their elements by value and can serve as map keys.
	shape := bindingShape(typ, make(map[types.Type]bool))
	return shape.run || (shape.lease && shape.clock)
}

// The sole map-key type exception: every executionMutationKey construction
// must use LeaseBinding.Canonical(), enforced below and by the shared-gate test.
// This is not an exemption for equality operators or switches on that type.
func bindingGuardMutationKey(typ types.Type) bool {
	if typ == nil {
		return false
	}
	named, ok := types.Unalias(typ).(*types.Named)
	return ok && named.Obj().Pkg() != nil && bindingGuardCanonicalPath(named.Obj().Pkg().Path()) == "wefthq.dev/weft/plugins/weft-local/pluginserver" && named.Obj().Name() == "executionMutationKey"
}
func bindingGuardCanonicalCall(expression ast.Expr, info *types.Info) bool {
	if expression == nil {
		return false
	}
	call, ok := ast.Unparen(expression).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection := info.Selections[selector]
	if selection == nil {
		return false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Name() != "Canonical" || method.Pkg() == nil || bindingGuardCanonicalPath(method.Pkg().Path()) != "wefthq.dev/weft/core/executor" {
		return false
	}
	signature, ok := method.Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return false
	}
	named, ok := types.Unalias(signature.Recv().Type()).(*types.Named)
	return ok && named.Obj().Name() == "LeaseBinding"
}
func sortedBindingGuardKeys(keys map[string]bool) []string {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
