// Command lint-timefmt rejects Format calls that emit variable-width RFC 3339
// timestamps. Timestamp values written to SQLite TEXT columns and later
// compared by ordering, range, or optimistic-concurrency queries must go
// through core/timefmt.Format so their lexical and chronological orders agree.
//
// Read paths are intentionally outside the rule: time.Parse and timefmt.Parse
// use RFC3339Nano on purpose so legacy and canonical rows both remain readable.
// Wire, token, environment, and payload encodings are also safe when a reader
// parses them back instead of comparing their strings lexically; those sites
// require a documented timefmt-format-allow waiver. Consequently, a grep for
// RFC3339Nano identifies candidates, not defects.
//
// The matcher does not key on the literal text "time.RFC3339Nano". It resolves
// the "time" package's import spelling per file (a rename such as
// `import t "time"`, or a dot-import) and follows layout values bound to a
// const or variable before the Format call (basic same-scope constant
// propagation, to a fixpoint over chains, with enclosing scopes inherited by
// closures). Both were false-negative gaps closed by release review batch 4.
//
// See docs/architecture/timestamp-encoding.md and core/timefmt for the encoding
// invariant and its fixed-width implementation.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// This file is scanned by the guard like any other. The matcher recognizes the
// AST selector shape by identifier names, so mentioning RFC3339Nano in comments
// and strings cannot manufacture a finding or defeat the non-vacuity check.
// Keep the canonical layout assembled from pieces so the guard source contains
// neither an offender selector nor a raw layout literal.
const (
	rfc3339TimestampPrefix = "2006-01-02" + "T15:04:05"
	canonicalLayout        = rfc3339TimestampPrefix + ".000000000Z07:00"
)

type config struct {
	waiverMarker string
}

var productionConfig = config{
	waiverMarker: "timefmt-format-allow:",
}

type finding struct {
	file string
	line int
	text string
}

type report struct {
	violations     []finding
	invalidWaivers []finding
	filesParsed    int
	formatCalls    int
	waived         int
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	switch name {
	case "vendor", "testdata":
		return true
	}
	return false
}

func isGeneratedName(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

func scan(root string, cfg config) (report, error) {
	result := report{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root && skipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || isGeneratedName(name) {
			return nil
		}

		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if ast.IsGenerated(file) {
			return nil
		}
		result.filesParsed++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		waivers, invalid := collectWaivers(file, fset, rel, cfg.waiverMarker)
		result.invalidWaivers = append(result.invalidWaivers, invalid...)

		// Resolve how the "time" package is spelled in this file (it may be
		// renamed or dot-imported) and which package/local identifiers are bound
		// to a variable-width layout, so an aliased selector or a layout stashed
		// in a const/var before the Format call is still detected.
		aliases, dotImported := resolveTimeAliases(file)
		env := &walkEnv{
			aliases: aliases,
			dot:     dotImported,
			fset:    fset,
			rel:     rel,
			waivers: waivers,
			cfg:     cfg,
			result:  &result,
		}
		pkgKnown := collectPackageLayoutIdents(file, env)
		ast.Walk(layoutVisitor{env: env, known: pkgKnown}, file)
		return nil
	})
	if err != nil {
		return report{}, err
	}
	sortFindings(result.violations)
	sortFindings(result.invalidWaivers)
	return result, nil
}

// resolveTimeAliases returns the identifier names under which the standard
// "time" package is imported in this file, plus whether it is dot-imported.
// A plain `import "time"` yields {"time"}; `import t "time"` yields {"t"};
// `import . "time"` sets dot=true (RFC3339Nano/RFC3339 become bare idents);
// `import _ "time"` is unreferenceable and contributes nothing.
func resolveTimeAliases(file *ast.File) (map[string]bool, bool) {
	aliases := map[string]bool{}
	dot := false
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != "time" {
			continue
		}
		switch {
		case spec.Name == nil:
			aliases["time"] = true
		case spec.Name.Name == ".":
			dot = true
		case spec.Name.Name == "_":
			// blank import: the package's identifiers cannot be named.
		default:
			aliases[spec.Name.Name] = true
		}
	}
	return aliases, dot
}

// classifyLayout reports whether expr denotes a variable-width timestamp layout
// under the given time-package aliases and set of layout-bound identifiers. It
// recognizes three shapes: an (aliased) time.RFC3339Nano / time.RFC3339
// selector, a raw non-canonical RFC 3339 layout literal, and an identifier the
// caller has already resolved to a layout (variable / const indirection, incl.
// bare RFC3339Nano / RFC3339 under a dot-import).
func classifyLayout(expr ast.Expr, aliases map[string]bool, dot bool, known map[string]bool) (string, bool) {
	switch value := expr.(type) {
	case *ast.SelectorExpr:
		pkg, ok := value.X.(*ast.Ident)
		if !ok || !aliases[pkg.Name] {
			return "", false
		}
		switch value.Sel.Name {
		case "RFC3339Nano", "RFC3339":
			return pkg.Name + "." + value.Sel.Name, true
		default:
			return "", false
		}
	case *ast.BasicLit:
		if value.Kind != token.STRING {
			return "", false
		}
		layout, err := strconv.Unquote(value.Value)
		if err != nil || !strings.Contains(layout, rfc3339TimestampPrefix) || layout == canonicalLayout {
			return "", false
		}
		return strconv.Quote(layout), true
	case *ast.Ident:
		if dot && (value.Name == "RFC3339Nano" || value.Name == "RFC3339") {
			return value.Name, true
		}
		if known[value.Name] {
			return value.Name + " (variable-width layout bound to this name)", true
		}
		return "", false
	default:
		return "", false
	}
}

// layoutBinding is a name<-value pair from an assignment or const/var spec,
// used to resolve variable-indirected layouts to a fixpoint.
type layoutBinding struct {
	name  string
	value ast.Expr
}

// resolveBindings extends seed with every name bound (directly or transitively)
// to a variable-width layout. The fixpoint handles chains like `b := a` where a
// is itself a layout.
func resolveBindings(seed map[string]bool, bindings []layoutBinding, aliases map[string]bool, dot bool) map[string]bool {
	known := make(map[string]bool, len(seed))
	for name := range seed {
		known[name] = true
	}
	for changed := true; changed; {
		changed = false
		for _, b := range bindings {
			if known[b.name] {
				continue
			}
			if _, ok := classifyLayout(b.value, aliases, dot, known); ok {
				known[b.name] = true
				changed = true
			}
		}
	}
	return known
}

// collectPackageLayoutIdents returns the package-scope const/var names in the
// file that are bound to a variable-width layout.
func collectPackageLayoutIdents(file *ast.File, env *walkEnv) map[string]bool {
	var bindings []layoutBinding
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
			continue
		}
		for _, spec := range gen.Specs {
			bindings = appendValueSpecBindings(bindings, spec)
		}
	}
	return resolveBindings(nil, bindings, env.aliases, env.dot)
}

// collectBlockLayoutIdents returns seed extended with the local names bound to a
// variable-width layout anywhere in body. It descends into nested control-flow
// blocks but not into nested function literals, which get their own scope.
func collectBlockLayoutIdents(body *ast.BlockStmt, seed map[string]bool, aliases map[string]bool, dot bool) map[string]bool {
	if body == nil {
		return seed
	}
	var bindings []layoutBinding
	ast.Inspect(body, func(node ast.Node) bool {
		switch stmt := node.(type) {
		case *ast.FuncLit:
			return false // nested function: separate scope
		case *ast.AssignStmt:
			if len(stmt.Lhs) == len(stmt.Rhs) {
				for i, lhs := range stmt.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						bindings = append(bindings, layoutBinding{name: id.Name, value: stmt.Rhs[i]})
					}
				}
			}
		case *ast.ValueSpec:
			bindings = appendValueSpecBindingsFrom(bindings, stmt)
		}
		return true
	})
	return resolveBindings(seed, bindings, aliases, dot)
}

func appendValueSpecBindings(bindings []layoutBinding, spec ast.Spec) []layoutBinding {
	vs, ok := spec.(*ast.ValueSpec)
	if !ok {
		return bindings
	}
	return appendValueSpecBindingsFrom(bindings, vs)
}

func appendValueSpecBindingsFrom(bindings []layoutBinding, vs *ast.ValueSpec) []layoutBinding {
	if len(vs.Names) != len(vs.Values) {
		return bindings
	}
	for i, name := range vs.Names {
		bindings = append(bindings, layoutBinding{name: name.Name, value: vs.Values[i]})
	}
	return bindings
}

// walkEnv carries the per-file matcher state shared across every function scope.
type walkEnv struct {
	aliases map[string]bool
	dot     bool
	fset    *token.FileSet
	rel     string
	waivers map[int]bool
	cfg     config
	result  *report
}

// layoutVisitor walks the AST tracking the layout-bound identifiers visible in
// the current scope. Entering a function (declaration or literal) widens the set
// with that body's local bindings; the enclosing set is inherited so a closure
// still sees an outer indirected layout.
type layoutVisitor struct {
	env   *walkEnv
	known map[string]bool
}

func (v layoutVisitor) Visit(node ast.Node) ast.Visitor {
	switch n := node.(type) {
	case *ast.FuncDecl:
		if n.Body == nil {
			return v
		}
		return layoutVisitor{env: v.env, known: collectBlockLayoutIdents(n.Body, v.known, v.env.aliases, v.env.dot)}
	case *ast.FuncLit:
		return layoutVisitor{env: v.env, known: collectBlockLayoutIdents(n.Body, v.known, v.env.aliases, v.env.dot)}
	case *ast.CallExpr:
		v.checkFormatCall(n)
		return v
	}
	return v
}

func (v layoutVisitor) checkFormatCall(call *ast.CallExpr) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Format" {
		return
	}
	v.env.result.formatCalls++
	if len(call.Args) == 0 {
		return
	}
	layout, variableWidth := classifyLayout(call.Args[0], v.env.aliases, v.env.dot, v.known)
	if !variableWidth {
		return
	}
	line := v.env.fset.Position(call.Pos()).Line
	if v.env.waivers[line] || v.env.waivers[line-1] {
		v.env.result.waived++
		return
	}
	v.env.result.violations = append(v.env.result.violations, finding{
		file: v.env.rel,
		line: line,
		text: fmt.Sprintf("Format(%s) emits a variable-width timestamp; use core/timefmt.Format for compared timestamp writes, or add // %s <reason> for a genuine wire/token encoding parsed back rather than lexically compared", layout, v.env.cfg.waiverMarker),
	})
}

// collectWaivers indexes valid per-line exceptions and separately records
// reasonless markers. Invalid markers fail the entire run even when another
// valid marker would suppress the nearby ordering violation.
func collectWaivers(file *ast.File, fset *token.FileSet, rel, marker string) (map[int]bool, []finding) {
	valid := make(map[int]bool)
	var invalid []finding
	for _, group := range file.Comments {
		for _, comment := range group.List {
			startLine := fset.Position(comment.Pos()).Line
			for offset, lineText := range strings.Split(comment.Text, "\n") {
				index := strings.Index(lineText, marker)
				if index < 0 {
					continue
				}
				line := startLine + offset
				reason := strings.TrimSpace(lineText[index+len(marker):])
				reason = strings.TrimSpace(strings.TrimSuffix(reason, "*/"))
				if reason == "" {
					invalid = append(invalid, finding{
						file: rel,
						line: line,
						text: "waiver requires a non-empty reason",
					})
					continue
				}
				valid[line] = true
			}
		}
	}
	return valid, invalid
}

func sortFindings(findings []finding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].file != findings[j].file {
			return findings[i].file < findings[j].file
		}
		if findings[i].line != findings[j].line {
			return findings[i].line < findings[j].line
		}
		return findings[i].text < findings[j].text
	})
}

func run(root string, cfg config) int {
	report, err := scan(root, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-timefmt:", err)
		return 2
	}
	if report.filesParsed == 0 || report.formatCalls == 0 {
		fmt.Fprintf(os.Stderr, "lint-timefmt: vacuous scan: parsed %d Go files and found %d Format calls; check the repository root and scanner configuration\n", report.filesParsed, report.formatCalls)
		return 2
	}
	if len(report.invalidWaivers) > 0 {
		fmt.Fprintf(os.Stderr, "lint-timefmt: %d invalid waiver(s):\n", len(report.invalidWaivers))
		for _, finding := range report.invalidWaivers {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", finding.file, finding.line, finding.text)
		}
		return 2
	}
	if len(report.violations) > 0 {
		fmt.Fprintf(os.Stderr, "lint-timefmt: %d variable-width timestamp Format call(s):\n", len(report.violations))
		for _, finding := range report.violations {
			fmt.Fprintf(os.Stderr, "  %s:%d  %s\n", finding.file, finding.line, finding.text)
		}
		return 1
	}
	fmt.Printf("lint-timefmt: OK (%d Go files; %d Format calls; %d waived)\n", report.filesParsed, report.formatCalls, report.waived)
	return 0
}

func main() {
	os.Exit(run(".", productionConfig))
}
