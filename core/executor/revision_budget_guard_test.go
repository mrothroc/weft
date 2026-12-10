package executor

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// These guards check production syntax, including inactive tags and direct local
// budget aliases. They do not follow arbitrarily renamed counters through helpers.
func revisionBudgetSources(t *testing.T) map[string]string {
	t.Helper()
	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	sources := map[string]string{}
	sourceFS := root.FS()
	err = fs.WalkDir(sourceFS, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		data, err := fs.ReadFile(sourceFS, name)
		if err != nil {
			return err
		}
		sources[name] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func TestNoInlineRevisionAccounting(t *testing.T) {
	sources := revisionBudgetSources(t)
	for _, problem := range inlineRevisionProblems(sources) {
		t.Error(problem)
	}
	for _, file := range []string{"executor/runtime_probe.go", "worker/workflow_probe.go"} {
		for _, tc := range []struct {
			body string
			bad  bool
		}{
			{body: "evaluationAttempt++; stageNum++; retryAttempt++; _ = owner.Used()"},
			{body: "_ = owner.TryAdmitRerun(); _ = owner.CanRerun()"},
			{body: "revisions++", bad: true},
			{body: "r.revisions += 1", bad: true},
			{body: "used = used + 1", bad: true},
			{body: "budget := lease.Contract.RevisionBudget; if attempt > budget {}", bad: true},
			{body: "limit := lease.Contract.RevisionBudget; allowance := limit; if attempt >= allowance {}", bad: true},
		} {
			probe := map[string]string{file: "//go:build guard_probe\n\npackage probe; func check(){" + tc.body + "}"}
			problems := inlineRevisionProblems(probe)
			if (len(problems) > 0) != tc.bad {
				t.Fatalf("control %q: %v", tc.body, problems)
			}
		}
	}
}

func revisionCounterExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		switch strings.ToLower(e.Name) {
		case "revisions", "revisioncount", "reruns", "used":
			return true
		}
	case *ast.SelectorExpr:
		return revisionCounterExpr(e.Sel)
	}
	return false
}

func inlineRevisionProblems(sources map[string]string) []string {
	var problems []string
	for name, source := range sources {
		if !strings.HasPrefix(name, "executor/runtime") && !strings.HasPrefix(name, "worker/workflow") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			aliases := map[string]bool{"budget": true, "limit": true}
			mentionsBudget := func(expr ast.Expr) bool {
				found := false
				ast.Inspect(expr, func(node ast.Node) bool {
					if id, ok := node.(*ast.Ident); ok && (aliases[id.Name] || id.Name == "RevisionBudget") {
						found = true
					}
					return true
				})
				return found
			}
			// Collect direct aliases to a fixed point; this is not interprocedural flow.
			for changed := true; changed; {
				changed = false
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if assign, ok := node.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
						for i, lhs := range assign.Lhs {
							if id, ok := lhs.(*ast.Ident); ok && !aliases[id.Name] && mentionsBudget(assign.Rhs[i]) {
								aliases[id.Name] = true
								changed = true
							}
						}
					}
					return true
				})
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				bad := false
				switch n := node.(type) {
				case *ast.IncDecStmt:
					bad = revisionCounterExpr(n.X)
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						if revisionCounterExpr(lhs) {
							if n.Tok == token.ADD_ASSIGN || n.Tok == token.SUB_ASSIGN {
								bad = true
							}
							for _, rhs := range n.Rhs {
								if binary, ok := rhs.(*ast.BinaryExpr); ok && (binary.Op == token.ADD || binary.Op == token.SUB) {
									bad = true
								}
							}
						}
					}
				case *ast.BinaryExpr:
					if n.Op == token.LSS || n.Op == token.LEQ || n.Op == token.GTR || n.Op == token.GEQ {
						// Percentage denominator guards are presentation, not usage comparisons.
						if fn.Name.Name != "revisionProgressPercent" && (mentionsBudget(n.X) || mentionsBudget(n.Y)) {
							bad = true
						}
					}
				}
				if bad {
					problems = append(problems, fmt.Sprintf("%s:%s: inline revision accounting outside RevisionBudget", name, fn.Name.Name))
				}
				return true
			})
		}
	}
	return problems
}

func TestSingleRevisionBudgetOwner(t *testing.T) {
	sources := revisionBudgetSources(t)
	for _, problem := range revisionOwnerProblems(sources) {
		t.Error(problem)
	}
	for _, extra := range []string{
		"package worker; type RevisionBudget struct{used int}",
		"package worker; func runWorkStage(){ _ = executor.NewRevisionBudget(2) }",
		"package worker; func bypass(){ _ = executor.RevisionBudget{} }",
		"package worker; func bypass(b *RevisionBudget){ b.used++ }",
	} {
		probe := map[string]string{}
		for name, source := range sources {
			probe[name] = source
		}
		probe["worker/workflow_probe.go"] = extra
		if len(revisionOwnerProblems(probe)) == 0 {
			t.Fatal("revision budget owner/construction outside acquisition escaped control")
		}
	}
}

func revisionOwnerProblems(sources map[string]string) []string {
	var problems []string
	declarations, writes := 0, 0
	for name, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if spec, ok := node.(*ast.TypeSpec); ok && strings.Contains(strings.ToLower(spec.Name.Name), "revisionbudget") {
				declarations++
				if name != "executor/revision_budget.go" || spec.Name.Name != "RevisionBudget" {
					problems = append(problems, name+": revision budget owner/construction outside acquisition")
				}
			}
			return true
		})
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					var called string
					switch fun := call.Fun.(type) {
					case *ast.Ident:
						called = fun.Name
					case *ast.SelectorExpr:
						called = fun.Sel.Name
					}
					if called == "NewRevisionBudget" && (name != "executor/runtime.go" || fn.Name.Name != "NewRunnerRuntime") && (name != "worker/workflow.go" || fn.Name.Name != "runWithFinalizer") {
						problems = append(problems, name+": revision budget owner/construction outside acquisition")
					}
				}
				if lit, ok := node.(*ast.CompositeLit); ok {
					isOwner := false
					switch typ := lit.Type.(type) {
					case *ast.Ident:
						isOwner = typ.Name == "RevisionBudget"
					case *ast.SelectorExpr:
						isOwner = typ.Sel.Name == "RevisionBudget"
					}
					if isOwner && (name != "executor/revision_budget.go" || fn.Name.Name != "NewRevisionBudget") {
						problems = append(problems, name+": revision budget owner/construction outside acquisition")
					}
				}
				if inc, ok := node.(*ast.IncDecStmt); ok {
					if field, ok := inc.X.(*ast.SelectorExpr); ok && field.Sel.Name == "used" && name != "executor/revision_budget.go" {
						problems = append(problems, name+": usage write outside admission")
					}
				}
				if assign, ok := node.(*ast.AssignStmt); ok && name != "executor/revision_budget.go" {
					for _, lhs := range assign.Lhs {
						if field, ok := lhs.(*ast.SelectorExpr); ok && field.Sel.Name == "used" {
							problems = append(problems, name+": usage write outside admission")
						}
					}
				}
				if name == "executor/revision_budget.go" {
					if inc, ok := node.(*ast.IncDecStmt); ok && revisionCounterExpr(inc.X) {
						writes++
						if fn.Name.Name != "TryAdmitRerun" {
							problems = append(problems, "usage write outside admission")
						}
					}
					if assign, ok := node.(*ast.AssignStmt); ok {
						for _, lhs := range assign.Lhs {
							if revisionCounterExpr(lhs) {
								problems = append(problems, "unexpected usage assignment outside canonical admission")
							}
						}
					}
				}
				return true
			})
		}
	}
	if declarations != 1 || writes != 1 {
		problems = append(problems, fmt.Sprintf("revision budget owner/construction outside acquisition: declarations=%d admission writes=%d", declarations, writes))
	}
	return problems
}
