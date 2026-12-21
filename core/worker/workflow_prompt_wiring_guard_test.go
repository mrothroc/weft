package worker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This guard checks construction syntax and explicit dependency fields. Runtime
// seam tests check actual transfers; this is not interprocedural identity proof.
func promptWiringProblems(root string) ([]string, error) {
	var problems []string
	sanctionedDir := filepath.Join(root, "core", "worker")
	if _, err := os.Stat(sanctionedDir); err != nil {
		sanctionedDir = filepath.Join(root, "worker")
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "vendor" || d.Name() == "staged" || d.Name() == "scratch" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		aliases := map[string]bool{}
		for _, im := range f.Imports {
			if strings.Trim(im.Path.Value, "\"") == "wefthq.dev/weft/core/worker" {
				name := "worker"
				if im.Name != nil {
					name = im.Name.Name
				}
				aliases[name] = true
			}
		}
		isWorker := f.Name.Name == "worker" && filepath.Base(filepath.Dir(path)) == "worker"
		matches := func(expr ast.Expr, name string) bool {
			switch x := expr.(type) {
			case *ast.Ident:
				return (isWorker || aliases["."]) && x.Name == name
			case *ast.SelectorExpr:
				base, ok := x.X.(*ast.Ident)
				return ok && aliases[base.Name] && x.Sel.Name == name
			}
			return false
		}
		rel, _ := filepath.Rel(root, path)
		handled := map[*ast.CompositeLit]bool{}
		functionValues := map[*ast.ValueSpec]bool{}
		checkFields := func(lit *ast.CompositeLit, location string) {
			fields := map[string]bool{}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					problems = append(problems, rel+": prompt wiring: positional RunOnceConfig")
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				value, nilLiteral := kv.Value.(*ast.Ident)
				fields[key.Name] = !nilLiteral || value.Name != "nil"
			}
			for _, name := range []string{"PromptContextExtractor", "Gates"} {
				if !fields[name] {
					problems = append(problems, location+": prompt wiring: missing "+name)
				}
			}
		}

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			allowed := isWorker && filepath.Dir(path) == sanctionedDir && ((filepath.Base(path) == "workflow.go" && fn.Name.Name == "NewWorkflowRunner") || (filepath.Base(path) == "loop.go" && fn.Name.Name == "NewWorkerLoop") || (filepath.Base(path) == "run_once_guards.go" && fn.Name.Name == "guardRunEffects"))
			// The shared host factory is recognized only when its complete body
			// transfers the captured gates and extractor to the returned runner.
			if rel == filepath.Join("internal", "daemon", "runcomposition", "capabilities.go") && explicitCapabilityWorkflowFactory(fn) {
				allowed = true
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if spec, ok := node.(*ast.ValueSpec); ok {
					functionValues[spec] = true
				}
				if expr, ok := node.(ast.Expr); ok && matches(expr, "NewWorkflowRunner") && !allowed {
					problems = append(problems, rel+":"+fn.Name.Name+": prompt wiring: new WorkflowRunner construction/reference")
				}
				lit, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if matches(lit.Type, "WorkflowRunner") {
					handled[lit] = true
				}
				if matches(lit.Type, "WorkflowRunner") && !allowed {
					problems = append(problems, rel+":"+fn.Name.Name+": prompt wiring: new WorkflowRunner construction")
				}
				if !matches(lit.Type, "RunOnceConfig") {
					return true
				}
				handled[lit] = true
				checkFields(lit, rel+":"+fn.Name.Name)

				return true
			})
		}
		// An alias can hide the checked literal/constructor spelling. Reject it
		// instead of advertising data-flow reach the inventory does not have.
		ast.Inspect(f, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 1 {
				if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "new" {
					if matches(call.Args[0], "RunOnceConfig") {
						problems = append(problems, rel+": prompt wiring: opaque RunOnceConfig allocation")
					}
					if matches(call.Args[0], "WorkflowRunner") {
						problems = append(problems, rel+": prompt wiring: new WorkflowRunner construction")
					}
				}
			}
			if lit, ok := node.(*ast.CompositeLit); ok && !handled[lit] {
				if matches(lit.Type, "RunOnceConfig") {
					checkFields(lit, rel+":global")
				}
				if matches(lit.Type, "WorkflowRunner") {
					problems = append(problems, rel+": prompt wiring: new WorkflowRunner construction")
				}
			}
			if spec, ok := node.(*ast.ValueSpec); ok && matches(spec.Type, "RunOnceConfig") && len(spec.Values) == 0 {
				problems = append(problems, rel+": prompt wiring: opaque zero RunOnceConfig")
			}
			if spec, ok := node.(*ast.ValueSpec); ok && matches(spec.Type, "WorkflowRunner") && len(spec.Values) == 0 {
				problems = append(problems, rel+": prompt wiring: opaque zero WorkflowRunner")
			}
			if spec, ok := node.(*ast.TypeSpec); ok && matches(spec.Type, "RunOnceConfig") {
				problems = append(problems, rel+": prompt wiring: opaque RunOnceConfig alias")
			}
			if spec, ok := node.(*ast.ValueSpec); ok {
				for _, value := range spec.Values {
					if matches(value, "NewWorkflowRunner") {
						problems = append(problems, rel+": prompt wiring: new WorkflowRunner construction/reference")
					}
					// Function-body expressions already use the construction
					// allowlist above. Inspect package initializers recursively
					// so calls, wrappers and function literals cannot hide one.
					if functionValues[spec] {
						continue
					}
					ast.Inspect(value, func(child ast.Node) bool {
						if expr, ok := child.(ast.Expr); ok && expr != value && matches(expr, "NewWorkflowRunner") {
							problems = append(problems, rel+": prompt wiring: new WorkflowRunner construction/reference")
						}
						return true
					})
				}
			}
			return true
		})
		return nil
	})
	return problems, err
}
func promptWiringRoot(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Clean(filepath.Join(cwd, ".."))
	for path := cwd; ; path = filepath.Dir(path) {
		if _, err := os.Stat(filepath.Join(path, "go.work")); err == nil {
			return path
		}
		if filepath.Dir(path) == path {
			return module
		}
	}
}
func TestWorkflowPromptConstructionWiring(t *testing.T) {
	problems, err := promptWiringProblems(promptWiringRoot(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}
func TestWorkflowPromptWiringGuardControls(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"complete", `func build(){_ = x.RunOnceConfig{PromptContextExtractor: extractor, Gates:gates}}`, ""},
		{"future-omits-extractor", `func build(){_ = x.RunOnceConfig{Gates:gates}}`, "missing PromptContextExtractor"},
		{"future-omits-gates", `func build(){_ = x.RunOnceConfig{PromptContextExtractor:extractor}}`, "missing Gates"},
		{"nil-extractor", `func build(){_ = x.RunOnceConfig{PromptContextExtractor:nil,Gates:gates}}`, "missing PromptContextExtractor"},
		{"direct-constructor", `func build(){_ = x.NewWorkflowRunner(nil,nil,nil,nil)}`, "new WorkflowRunner construction"},
		{"constructor-alias", `func build(){ctor:=x.NewWorkflowRunner;_ = ctor}`, "new WorkflowRunner construction"},
		{"literal", `func build(){_ = x.WorkflowRunner{}}`, "new WorkflowRunner construction"},
		{"type-alias", `type Config = x.RunOnceConfig`, "opaque RunOnceConfig alias"},
		{"global-config", `var cfg = x.RunOnceConfig{Gates:gates}`, "missing PromptContextExtractor"},
		{"zero-config", `var cfg x.RunOnceConfig`, "opaque zero RunOnceConfig"},
		{"global-runner", `var runner = x.WorkflowRunner{}`, "new WorkflowRunner construction"},
		{"global-constructor-call", `var runner = x.NewWorkflowRunner(nil,nil,nil,nil)`, "new WorkflowRunner construction/reference"},
		{"global-parenthesized-constructor", `var runner = (x.NewWorkflowRunner)(nil,nil,nil,nil)`, "new WorkflowRunner construction/reference"},
		{"global-wrapped-constructor", `var runner = wrap(x.NewWorkflowRunner(nil,nil,nil,nil))`, "new WorkflowRunner construction/reference"},
		{"global-function-constructor", `var runner = func()*x.WorkflowRunner{return x.NewWorkflowRunner(nil,nil,nil,nil)}()`, "new WorkflowRunner construction/reference"},
		{"global-nested-constructor", `var runners = []any{x.NewWorkflowRunner(nil,nil,nil,nil)}`, "new WorkflowRunner construction/reference"},
		{"global-multi-value-constructor", `var other, runner = unrelated(), x.NewWorkflowRunner(nil,nil,nil,nil)`, "new WorkflowRunner construction/reference"},
		{"zero-runner", `var runner x.WorkflowRunner`, "opaque zero WorkflowRunner"},
		{"local-zero-runner", `func build(){var runner x.WorkflowRunner;_ = runner}`, "opaque zero WorkflowRunner"},
		{"new-config", `func build(){_ = new(x.RunOnceConfig)}`, "opaque RunOnceConfig allocation"},
		{"new-runner", `func build(){_ = new(x.WorkflowRunner)}`, "new WorkflowRunner construction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "future-placement")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			source := `package placement;import x "wefthq.dev/weft/core/worker";` + tc.body
			if err := os.WriteFile(filepath.Join(dir, "path.go"), []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
			problems, err := promptWiringProblems(root)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(problems, "\n")
			if tc.want == "" && joined != "" {
				t.Fatal(joined)
			}
			if tc.want != "" && !strings.Contains(joined, tc.want) {
				t.Fatalf("mutation did not fire %q: %s", tc.want, joined)
			}
		})
	}
}

func TestWorkflowPromptWiringGuardSanctionedValueSpec(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "core", "worker")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := `package worker
func NewWorkerLoop(){var runner = NewWorkflowRunner(nil,nil,nil,nil);_ = runner}
`
	if err := os.WriteFile(filepath.Join(dir, "loop.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	problems, err := promptWiringProblems(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("sanctioned function initializer was rejected: %v", problems)
	}
}

func TestWorkflowPromptWiringGuardConfiguredCapabilityFactory(t *testing.T) {
	body := `{ w := worker.NewWorkflowRunner(reporter, factory, provisioner, c.Gates); w.SetPromptContextExtractor(c.Prompts); w.SetGateContextValidator(c.GateContexts); w.SetCompletionEvidenceQuestion(c.completionQuestion); w.SetRetryPolicyProvider(c.retryPolicy); return w }`
	for _, tc := range []struct {
		name, body string
		accepted   bool
	}{
		{"explicit-objects", body, true},
		{"missing-extractor", strings.Replace(body, "w.SetPromptContextExtractor(c.Prompts);", "", 1), false},
		{"missing-context-validator", strings.Replace(body, "w.SetGateContextValidator(c.GateContexts);", "", 1), false},
		{"replaced-context-validator", strings.Replace(body, "c.GateContexts", "nil", 1), false},
		{"replaced-gates", strings.Replace(body, "c.Gates", "nil", 1), false},
		{"replaced-extractor", strings.Replace(body, "c.Prompts", "nil", 1), false},
		{"missing-retry-policy", strings.Replace(body, "w.SetRetryPolicyProvider(c.retryPolicy);", "", 1), false},
		{"replaced-retry-policy", strings.Replace(body, "c.retryPolicy", "nil", 1), false},
		{"other-return", strings.Replace(body, "return w", "return other", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "internal", "daemon", "runcomposition", "capabilities.go")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			source := `package runcomposition
import "wefthq.dev/weft/core/worker"
func (c Capabilities) Workflow(reporter, factory, provisioner any) any ` + tc.body
			if err := os.WriteFile(path, []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
			problems, err := promptWiringProblems(root)
			if err != nil {
				t.Fatal(err)
			}
			if (len(problems) == 0) != tc.accepted {
				t.Fatalf("accepted=%v problems=%v", tc.accepted, problems)
			}
		})
	}
}

func explicitCapabilityWorkflowFactory(fn *ast.FuncDecl) bool {
	ident := func(expr ast.Expr, name string) bool { v, ok := expr.(*ast.Ident); return ok && v.Name == name }
	member := func(expr ast.Expr, owner, name string) bool {
		v, ok := expr.(*ast.SelectorExpr)
		return ok && ident(v.X, owner) && v.Sel.Name == name
	}
	if fn.Name.Name != "Workflow" || fn.Recv == nil || len(fn.Recv.List) != 1 || fn.Body == nil || len(fn.Body.List) != 6 {
		return false
	}
	receiver := fn.Recv.List[0]
	if len(receiver.Names) != 1 || receiver.Names[0].Name != "c" || !ident(receiver.Type, "Capabilities") {
		return false
	}
	assignment, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || assignment.Tok != token.DEFINE || len(assignment.Lhs) != 1 || !ident(assignment.Lhs[0], "w") || len(assignment.Rhs) != 1 {
		return false
	}
	constructor, ok := assignment.Rhs[0].(*ast.CallExpr)
	if !ok || !member(constructor.Fun, "worker", "NewWorkflowRunner") || len(constructor.Args) != 4 {
		return false
	}
	if !ident(constructor.Args[0], "reporter") || !ident(constructor.Args[1], "factory") || !ident(constructor.Args[2], "provisioner") || !member(constructor.Args[3], "c", "Gates") {
		return false
	}
	statement, ok := fn.Body.List[1].(*ast.ExprStmt)
	if !ok {
		return false
	}
	setter, ok := statement.X.(*ast.CallExpr)
	if !ok || !member(setter.Fun, "w", "SetPromptContextExtractor") || len(setter.Args) != 1 || !member(setter.Args[0], "c", "Prompts") {
		return false
	}
	contextStatement, ok := fn.Body.List[2].(*ast.ExprStmt)
	if !ok {
		return false
	}
	contextSetter, ok := contextStatement.X.(*ast.CallExpr)
	if !ok || !member(contextSetter.Fun, "w", "SetGateContextValidator") || len(contextSetter.Args) != 1 || !member(contextSetter.Args[0], "c", "GateContexts") {
		return false
	}
	questionStatement, ok := fn.Body.List[3].(*ast.ExprStmt)
	if !ok {
		return false
	}
	questionSetter, ok := questionStatement.X.(*ast.CallExpr)
	if !ok || !member(questionSetter.Fun, "w", "SetCompletionEvidenceQuestion") || len(questionSetter.Args) != 1 || !member(questionSetter.Args[0], "c", "completionQuestion") {
		return false
	}
	retryStatement, ok := fn.Body.List[4].(*ast.ExprStmt)
	if !ok {
		return false
	}
	retrySetter, ok := retryStatement.X.(*ast.CallExpr)
	if !ok || !member(retrySetter.Fun, "w", "SetRetryPolicyProvider") || len(retrySetter.Args) != 1 || !member(retrySetter.Args[0], "c", "retryPolicy") {
		return false
	}
	result, ok := fn.Body.List[5].(*ast.ReturnStmt)
	return ok && len(result.Results) == 1 && ident(result.Results[0], "w")
}

func TestHumanPromptNeverReadsHandlerHints(t *testing.T) {
	for _, dir := range []string{".", "../executor"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatal(dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"escalation_handler.`) || filepath.Base(file) != "escalation_prompt.go" && strings.Contains(string(data), ".EscalationPrompt(") {
				t.Errorf("human question bypass in %s", file)
			}
		}
	}
}
