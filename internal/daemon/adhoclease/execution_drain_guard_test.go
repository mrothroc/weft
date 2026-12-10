package adhoclease

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

func executionDrainViolations(sources map[string][]byte) []string {
	set := token.NewFileSet()
	var violations []string
	for name, source := range sources {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, source, 0)
		if err != nil {
			violations = append(violations, err.Error())
			continue
		}
		reported := make(map[token.Pos]bool)
		check := func(pos token.Pos, sql string) {
			normalized := strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) {
					return -1
				}
				return unicode.ToLower(r)
			}, sql)
			for _, predicate := range []string{"phasenotin('not_started','drained')", "phase<>'drained'", "phase!='drained'"} {
				if strings.Contains(normalized, predicate) && !reported[pos] {
					reported[pos] = true
					violations = append(violations, fmt.Sprintf("%s: use unresolvedDrainWhere for the drain phase predicate", set.Position(pos)))
				}
			}
		}
		joined := make(map[*ast.BinaryExpr]bool)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "unresolvedDrainWhere" {
				continue
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch expr := node.(type) {
				case *ast.BasicLit:
					if expr.Kind == token.STRING {
						value, _ := strconv.Unquote(expr.Value)
						check(expr.Pos(), value)
					}
				case *ast.BinaryExpr:
					if expr.Op == token.ADD && !joined[expr] {
						checkAdjacentDrainLiterals(expr, joined, check)
					}
				}
				return true
			})
		}
	}
	slices.Sort(violations)
	return violations
}

// Walk a + chain in operand order. Nonliteral operands end a run, while
// parentheses preserve adjacency.
func checkAdjacentDrainLiterals(expr ast.Expr, joined map[*ast.BinaryExpr]bool, check func(token.Pos, string)) {
	var run strings.Builder
	var start token.Pos
	var count int
	flush := func() {
		if count > 1 {
			check(start, run.String())
		}
		run.Reset()
		count = 0
	}
	var walk func(ast.Expr)
	walk = func(expr ast.Expr) {
		switch expr := ast.Unparen(expr).(type) {
		case *ast.BinaryExpr:
			if expr.Op == token.ADD {
				joined[expr] = true
				walk(expr.X)
				walk(expr.Y)
				return
			}
		case *ast.BasicLit:
			if expr.Kind == token.STRING {
				if count == 0 {
					start = expr.Pos()
				}
				value, _ := strconv.Unquote(expr.Value)
				run.WriteString(value)
				count++
				return
			}
		}
		flush()
	}
	walk(expr)
	flush()
}

func TestExecutionDrainPhaseGuard(t *testing.T) {
	sources, err := continuityProductionSources()
	if err != nil {
		t.Fatal(err)
	}
	if violations := executionDrainViolations(sources); len(violations) != 0 {
		t.Fatalf("raw execution drain predicates:\n%s", strings.Join(violations, "\n"))
	}
}

func TestExecutionDrainPhaseGuardControls(t *testing.T) {
	const header = "package adhoclease\n"
	for _, tc := range []struct {
		name, snippet string
		want          int
	}{
		{"not-in", "var q = `d.PHASE NOT IN ('not_started', 'drained')`", 1},
		{"angle-inequality", "var q = \"phase\\t<>\\n'drained'\"", 1},
		{"bang-inequality", "var q = `phase != 'drained'`", 1},
		{"split-not-in", "var q = prefix + (\"d.phase NOT \" + \"IN (\") + \"'not_started','drained')\"", 1},
		{"split-angle-inequality", "var q = `d.pha` + \"se <\" + \"> 'drained'\" + suffix", 1},
		{"split-bang-inequality", "var q = \"phase\" + \" != \" + \"'drained'\"", 1},
		{"literal-in-expression", "var q = prefix + \"d.phase!='drained'\" + suffix", 1},
		{"separated-literals", "var q = \"d.phase\" + opaque + \"<>'drained'\"", 0},
		{"receipt-reader", "var q = `d.phase='drained'`", 0},
		{"sole-owner", "func unresolvedDrainWhere(strict bool) string { return \"d.phase<>\" + \"'drained'\" }", 0},
		{"same-name-method", "func (s Store) unresolvedDrainWhere() string { return \"d.phase!='drained'\" }", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := map[string][]byte{"probe.go": []byte(header + tc.snippet)}
			if violations := executionDrainViolations(sources); len(violations) != tc.want {
				t.Fatalf("violations=%d, want %d: %v", len(violations), tc.want, violations)
			}
		})
	}
}
