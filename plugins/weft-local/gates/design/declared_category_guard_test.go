package design

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestGuard_EveryRegisteredDesignGateCategoryIsADimension closes the CLASS of
// defect that let SecurityHeuristicGate emit Category "Security" into a scoring
// pipeline that had no "Security" dimension: the finding matched no dimension,
// so it was silently dropped from the weighted score.
//
// The guard fails, by name, when ANY gate registered in
// DesignReviewGateFactories() can emit a Category that is not a DesignDimension
// name. Both lists are DERIVED, never re-listed:
//
//   - the gate set comes from calling DesignReviewGateFactories();
//   - the dimension set comes from reading DesignDimensions.
//
// It has two arms, because either one alone is blind to a real failure:
//
//	Arm 1 (emitted vs dimensions). Every Category string LITERAL that appears in
//	the gate's own source — whether in a composite literal `gate.Finding{Category: ...}`
//	or an assignment `x.Category = ...` — must be a DesignDimension name. This is
//	what catches a typo or a botched rename in the gate body, which the declared
//	list cannot see.
//
//	Arm 1 has TWO scopes, and both run:
//
//	  (a) PACKAGE-WIDE NET. EVERY Category literal found anywhere in the gate's
//	      package is required to be a dimension name — every function and method,
//	      every receiver type, AND package-level var/const initializer values
//	      (e.g. `var table = []gate.Finding{{Category: "X"}}`). A registered gate
//	      can delegate to a helper struct or a package-level table in the same
//	      package, so a literal owned by neither the gate's own receiver nor a
//	      free function still reaches the score. This net does not attribute the
//	      literal to a gate; it refuses the literal outright.
//	  (b) ATTRIBUTED CHECK. Literals are attributed to the gate by the receiver
//	      type of the enclosing function, and the gate's own attributed set is
//	      checked against the dimension names (redundant with the net, but it
//	      produces the better error: it names the gate, and it is the set Arm 2
//	      then reconciles against DeclaredCategories).
//
//	Arm 2 (emitted vs declared). Two directions, both fatal:
//	  (a) every ATTRIBUTED emitted Category must be listed in the gate's
//	      DeclaredCategories() — a gate that emits a category it never declared
//	      would opt the run into coverage accounting for one name and then score
//	      under another;
//	  (b) every DECLARED category must be emittable somewhere the gate can reach
//	      — its own attributed methods OR a free function / package-level table in
//	      its package. A declaration nothing can emit is the mirror defect: a
//	      declared dimension is treated as JUDGED, so a stale declaration earns
//	      full credit on a dimension no code can penalize. The scope for (b)
//	      deliberately EXCLUDES a category emitted only by a different registered
//	      gate's receiver, even in the same package: sharing a package with a gate
//	      that emits Depth does not let this gate emit Depth.
//	  Arm 2's reach is therefore narrower than Arm 1's in one direction (it
//	  attributes emitted literals only to the gate's own receiver) and
//	  deliberately strict in the other. A registered gate that does not implement
//	  CategoryDeclarer at all is failed closed: its categories cannot be
//	  reconciled with coverage accounting.
//
// Arm 1's reach, stated honestly: it inspects Category string literals and
// package-level string constants referenced from a Category field, in non-test
// .go files of each registered gate's OWN package (derived via `go list`, so a
// gate living in another package is scanned in that package). A Category value
// computed at runtime, loaded from data, or aliased through a non-constant
// variable is NOT resolved; the guard fails loudly naming the file:line rather
// than pretending it saw nothing.
func TestGuard_EveryRegisteredDesignGateCategoryIsADimension(t *testing.T) {
	dimensions := dimensionNames(DesignDimensions)
	if len(dimensions) == 0 {
		t.Fatal("DesignDimensions is empty; refusing to treat an empty dimension set as satisfying the guard")
	}

	factories := DesignReviewGateFactories(nil)
	if len(factories) == 0 {
		t.Fatal("DesignReviewGateFactories returned no gates; a degenerate scan must not pass")
	}

	// One scan per registered gate, kept for the package-wide net in phase 2.
	type gateScan struct {
		name     string
		baseType string
		dir      string
		scan     categoryScan
	}
	scans := make([]gateScan, 0, len(factories))

	// PHASE 1 — per-gate. The attributed arm and the declared arm run here so a
	// failure names the registered gate responsible for the category literal.
	for _, newGate := range factories {
		g := newGate()
		if g == nil {
			t.Fatal("DesignReviewGateFactories returned a constructor that produced a nil gate")
		}
		gateName := g.Name()

		dir := packageDir(t, g)
		files := goFiles(t, dir)
		if len(files) == 0 {
			t.Fatalf("gate %s resolves to package dir %q with no non-test .go files; a degenerate scan must not pass",
				gateName, dir)
		}

		scan := scanCategories(t, dir, files)

		// Attribute this gate's literals by the receiver type of the enclosing
		// function, so a shared package does not mis-attribute another gate's
		// literals to this gate.
		baseType := gateTypeName(g)
		emitted := scan.byReceiver[baseType]

		// Arm 1a: every category ATTRIBUTED to this gate must name a dimension.
		for _, ec := range emitted {
			if !dimensions[ec.value] {
				t.Fatalf("gate %s (%s) can emit Category %q (%s) which is not a DesignDimension name; "+
					"a finding in that category matches no dimension and is silently dropped from the score.\n"+
					"DesignDimension names: %s",
					gateName, baseType, ec.value, ec.pos, strings.Join(sortedKeys(dimensions), ", "))
			}
		}

		// Arm 2: the gate must declare every category it can emit.
		declarer, ok := g.(gate.CategoryDeclarer)
		if !ok {
			t.Fatalf("registered gate %s does not implement CategoryDeclarer; its emitted categories cannot be "+
				"reconciled with coverage accounting, so it must be failed closed (implement it or remove it from "+
				"DesignReviewGateFactories)", gateName)
		}
		declared := map[string]bool{}
		for _, name := range declarer.DeclaredCategories() {
			if !dimensions[name] {
				t.Fatalf("gate %s declares category %q which is not a DesignDimension name", gateName, name)
			}
			declared[name] = true
		}

		// Degenerate-scan floor. A registered gate that declares categories in a
		// package where the scanner resolved ZERO literals is exactly the state a
		// broken scan produces (e.g. an Inspect callback switching on the wrong
		// variable), and every declaration would otherwise fall through the check
		// below as "not attributed". Refuse it outright.
		if len(declared) > 0 && len(scan.all()) == 0 {
			t.Fatalf("gate %s declares %d categories but NO Category literal resolved anywhere in package %s; "+
				"a degenerate scan must not pass. If the declarations are real, the scanner is broken.",
				gateName, len(declared), dir)
		}

		for _, ec := range emitted {
			if !declared[ec.value] {
				t.Fatalf("gate %s can emit Category %q (%s) but does not declare it; "+
					"coverage accounting would evaluate a different dimension than the finding scores against",
					gateName, ec.value, ec.pos)
			}
		}

		// Arm 2b: every DECLARED category must be emittable somewhere this gate
		// can reach. A declaration no literal supports is the mirror defect this
		// release already fixed once: coverageForRun treats a declared dimension
		// as JUDGED, so a stale declaration earns unconditional full credit on a
		// dimension no code can ever penalize. It was also how a degenerate scan
		// (zero literals resolved) could pass silently — every declaration fell to
		// a log line.
		//
		// The scope rule is: declared ∈ emitted ∪ packageLevel.
		//   - `emitted` is this gate's OWN attributed set (its methods).
		//   - `packageLevel` is free functions and package-level var/const tables
		//     in the package — helpers a gate may legitimately delegate to, because
		//     this gate's own source can reach them.
		// A category emitted ONLY by another registered gate's receiver is NOT
		// accepted: "SecurityHeuristicGate declares Depth" must fail even though
		// StructuralGate emits Depth in the same package. Sharing a package with a
		// gate that can emit a category does not make THIS gate able to emit it,
		// and crediting it would score a dimension this gate never judges.
		for name := range declared {
			if emittedContains(emitted, name) || emittedContains(scan.packageLevel, name) {
				continue
			}
			t.Fatalf("gate %s declares category %q but no Category literal for it exists in this gate's own "+
				"methods or in a package-level/free-function helper in %s. A declared category that nothing can "+
				"emit makes coverage accounting treat the dimension as judged and award it full credit "+
				"unconditionally; a declaration must be backed by an actual emission.",
				gateName, name, dir)
		}

		scans = append(scans, gateScan{name: gateName, baseType: baseType, dir: dir, scan: scan})
	}

	// PHASE 2 — package-wide safety net. EVERY Category literal in a registered
	// gate's package must be a dimension name, regardless of which receiver or
	// function owns it. This is what catches a literal in a helper struct the gate
	// delegates to, or in a package-level var/const initializer, that no gate's
	// own receiver attribution would claim. It runs after phase 1 so an
	// attributable literal is reported by gate name first.
	for _, gs := range scans {
		for _, ec := range gs.scan.all() {
			if !dimensions[ec.value] {
				t.Fatalf("package %s (gate %s) contains Category %q (%s) which is not a DesignDimension name; "+
					"a registered gate lives in this package, directly or via a delegated helper, so a "+
					"finding in that category could be silently dropped from the score.\n"+
					"DesignDimension names: %s",
					gs.dir, gs.name, ec.value, ec.pos, strings.Join(sortedKeys(dimensions), ", "))
			}
		}
	}
}

// categoryScan is the parsed result for one package.
type categoryScan struct {
	// byReceiver maps a receiver type name to the Category literals emitted by
	// functions/methods with that receiver.
	byReceiver map[string][]categoryLiteral
	// packageLevel holds Category literals not attributed to any receiver type:
	// free functions and package-level var/const initializer values.
	packageLevel []categoryLiteral
}

// all returns every Category literal found in the package, attributed or not.
// This is the set the package-wide net consumes, so a literal owned by any
// receiver type (not just the gate's) is in scope.
func (s categoryScan) all() []categoryLiteral {
	out := make([]categoryLiteral, 0, len(s.packageLevel))
	out = append(out, s.packageLevel...)
	for _, lits := range s.byReceiver {
		out = append(out, lits...)
	}
	return out
}

// categoryLiteral is one resolved Category string and the file:line it came from.
type categoryLiteral struct {
	value string
	pos   string
}

// dimensionNames indexes DesignDimensions by name.
func dimensionNames(dims []gate.Dimension) map[string]bool {
	out := make(map[string]bool, len(dims))
	for _, d := range dims {
		out[d.Name] = true
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func emittedContains(emitted []categoryLiteral, name string) bool {
	for _, e := range emitted {
		if e.value == name {
			return true
		}
	}
	return false
}

// gateTypeName returns the base type name of a gate's concrete type.
func gateTypeName(g gate.Gate[DesignInput]) string {
	rt := reflect.TypeOf(g)
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	return rt.Name()
}

// packageDir maps a gate's concrete type to the source directory of its package
// via `go list`, so a gate added from a different package is scanned where it
// actually lives rather than in a hardcoded directory.
func packageDir(t *testing.T, g gate.Gate[DesignInput]) string {
	t.Helper()
	rt := reflect.TypeOf(g)
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	pkgPath := rt.PkgPath()
	if pkgPath == "" {
		t.Fatalf("cannot resolve package path for gate %T; the static arm cannot be scoped", g)
	}
	out, err := exec.Command("go", "list", "-f", "{{.Dir}}", pkgPath).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", pkgPath, err)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		t.Fatalf("go list %s returned no directory; refusing to scan nothing", pkgPath)
	}
	return dir
}

// goFiles lists the non-test .go files of dir.
func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	var files []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, name))
	}
	sort.Strings(files)
	return files
}

// scanCategories parses every file in the package and resolves Category string
// literals, package-level string constants, and the receiver type of the
// enclosing function. It stops with a named file:line on any Category value it
// cannot resolve, rather than silently skipping it.
func scanCategories(t *testing.T, dir string, files []string) categoryScan {
	t.Helper()
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, f := range files {
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s in %s: %v", f, dir, err)
		}
		parsed = append(parsed, af)
	}

	consts := collectStringConsts(parsed)

	scan := categoryScan{byReceiver: map[string][]categoryLiteral{}}
	for _, af := range parsed {
		for _, decl := range af.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				receiver := receiverTypeName(d)
				for _, lit := range categoryLiteralsIn(t, fset, d.Body, consts) {
					if receiver != "" {
						scan.byReceiver[receiver] = append(scan.byReceiver[receiver], lit)
					} else {
						scan.packageLevel = append(scan.packageLevel, lit)
					}
				}
			case *ast.GenDecl:
				// Package-level var/const initializer values. A gate can reach a
				// shared table of findings without going through its own receiver,
				// so these literals belong to the package-wide net too.
				if d.Tok != token.VAR && d.Tok != token.CONST {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, val := range vs.Values {
						scan.packageLevel = append(scan.packageLevel, categoryLiteralsInNode(t, fset, val, consts)...)
					}
				}
			}
		}
	}
	return scan
}

// receiverTypeName returns the base type name of a function's receiver, or ""
// for a free function.
func receiverTypeName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	expr := fd.Recv.List[0].Type
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		default:
			return ""
		}
	}
}

// collectStringConsts resolves package-level string constants so a Category
// field written as an identifier resolves to its value.
func collectStringConsts(parsed []*ast.File) map[string]string {
	consts := map[string]string{}
	for _, af := range parsed {
		for _, decl := range af.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			var inherited []ast.Expr
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				values := vs.Values
				if len(values) == 0 {
					values = inherited
				}
				for i, n := range vs.Names {
					if i < len(values) {
						if lit, ok := stringLiteralValue(values[i], consts); ok {
							consts[n.Name] = lit
						}
					}
				}
				inherited = values
			}
		}
	}
	return consts
}

// categoryLiteralsIn finds every Category value assigned in a function body:
// composite literal fields and selector assignments.
func categoryLiteralsIn(t *testing.T, fset *token.FileSet, body *ast.BlockStmt, consts map[string]string) []categoryLiteral {
	t.Helper()
	if body == nil {
		return nil
	}
	return categoryLiteralsInNode(t, fset, body, consts)
}

// categoryLiteralsInNode finds every Category value assigned anywhere under n:
// composite literal fields and selector assignments. It accepts any node so the
// package-wide net can scan var/const initializer expressions as well as bodies.
func categoryLiteralsInNode(t *testing.T, fset *token.FileSet, n ast.Node, consts map[string]string) []categoryLiteral {
	t.Helper()
	if n == nil {
		return nil
	}
	var out []categoryLiteral
	ast.Inspect(n, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CompositeLit:
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || key.Name != "Category" {
					continue
				}
				out = append(out, resolveCategory(t, fset, kv.Value, consts))
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Category" {
					continue
				}
				if i >= len(node.Rhs) {
					continue
				}
				out = append(out, resolveCategory(t, fset, node.Rhs[i], consts))
			}
		}
		return true
	})
	return out
}

// resolveCategory resolves a Category value expression to its string, or fails
// by name when it cannot.
func resolveCategory(t *testing.T, fset *token.FileSet, expr ast.Expr, consts map[string]string) categoryLiteral {
	t.Helper()
	pos := fset.Position(expr.Pos()).String()
	if lit, ok := stringLiteralValue(expr, consts); ok {
		return categoryLiteral{value: lit, pos: pos}
	}
	t.Fatalf("cannot resolve Category value at %s; the guard's static arm only resolves string literals and "+
		"package-level string constants. Provide a literal/constant or narrow this guard deliberately: %s",
		pos, exprString(expr))
	return categoryLiteral{}
}

func stringLiteralValue(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return v, true
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.ParenExpr:
		return stringLiteralValue(e.X, consts)
	}
	return "", false
}

func exprString(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Value
	case *ast.Ident:
		return e.Name
	case *ast.CallExpr:
		return "call expression"
	case *ast.BinaryExpr:
		return "binary expression"
	}
	return reflect.TypeOf(expr).String()
}
