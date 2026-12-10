package worker

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Capture admission/control methods remain outside the reporting projection;
// this corpus pins fresh execution and the only physical legacy writer.
func reportingViolations(name string, source []byte) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return []string{err.Error()}
	}
	var violations []string
	aliases := map[string]bool{}
	for range 3 {
		ast.Inspect(f, func(node ast.Node) bool {
			assign, ok := node.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, rhs := range assign.Rhs {
				if i >= len(assign.Lhs) {
					break
				}
				path := selectorPath(rhs)
				if strings.Contains(path, "config.Reporter") || strings.Contains(path, "config.Checkpoints") || strings.Contains(path, "config.Metrics") || aliases[path] {
					if name, ok := assign.Lhs[i].(*ast.Ident); ok {
						aliases[name.Name] = true
					}
				}
			}
			return true
		})
	}

	ast.Inspect(f, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		switch sel.Sel.Name {
		case "AckTask", "Progress", "Complete", "Fail", "Escalate", "ReportOutput", "EnterWorkflowState", "RecordGateEvaluation", "SaveCheckpoint", "DeleteCheckpoint", "RecordGateResult", "RecordWorkspaceDisposition", "RecordWorkspaceRenewal":
		default:
			return true
		}
		receiver := selectorPath(sel.X)
		raw := aliases[receiver] || strings.Contains(receiver, "config.Reporter") || strings.Contains(receiver, "config.Checkpoints") || strings.Contains(receiver, "config.Metrics") || strings.Contains(receiver, "config.Provisioner")
		if strings.HasPrefix(name, "loop") && name != "loop_resume.go" && (receiver == "w.reporter" || receiver == "w.checkpointStore") {
			raw = true
		}
		if raw {
			violations = append(violations, "direct raw reporting port: "+receiver+"."+sel.Sel.Name)
		}
		return true
	})
	return violations
}
func selectorPath(e ast.Expr) string {
	switch n := e.(type) {
	case *ast.Ident:
		return n.Name
	case *ast.SelectorExpr:
		return selectorPath(n.X) + "." + n.Sel.Name
	}
	return ""
}
func TestRunPathReportingThroughSink(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, "_test.go") || !strings.HasSuffix(name, ".go") {
			continue
		}
		if !strings.HasPrefix(name, "run_once") && !strings.HasPrefix(name, "loop") {
			continue
		}
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if problems := reportingViolations(name, source); len(problems) > 0 {
			t.Errorf("%s: %v", name, problems)
		}
	}
	// Closed data-flow witnesses: runtime/workflow use these projected deps, and
	// only LegacyEventSink receives the guarded physical writers.
	witnesses := map[string][]string{
		"run_once_workspace.go": {"executor.NewLegacyEventSink(", "executor.NewSinkTaskSource(", "executor.NewSinkProvisioner(", "executor.NewSinkCheckpointStore(", "executor.NewSinkMetricsCollector("},
		"run_once_body.go":      {"d.source).WithMetrics(d.metrics)", "Source: d.source", "runtime.SetCheckpointStore(d.checkpoints)"},
		"loop_lease_loss.go":    {"scoped.reporter, scoped.provisioner, scoped.checkpointStore = d.source, d.provisioner, d.checkpoints"},
		"loop_resume.go":        {"w.executionLoop(handle).processCheckpoint(handle.Context(), &copy)"},
		"run_once_guards.go":    {"workflow.reporter = d.source", "workflow.checkpointStore = d.checkpoints"},
	}
	for file, required := range witnesses {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, witness := range required {
			if !strings.Contains(string(source), witness) {
				t.Errorf("missing sink data-flow witness %s: %s", file, witness)
			}
		}
	}
}
func TestRunPathReportingGuardNegativeControl(t *testing.T) {
	alias := []byte(`package worker; func leak(r *RunOnceExecutor){ raw:=r.config.Reporter;raw.Progress(nil,"",10,"direct") }`)
	if len(reportingViolations("run_once_body.go", alias)) == 0 {
		t.Fatal("reporting guard accepted raw port alias")
	}
	source := []byte(`package worker; func leak(r *RunOnceExecutor){ r.config.Reporter.Progress(nil,"",10,"direct") }`)
	if len(reportingViolations("run_once_body.go", source)) == 0 {
		t.Fatal("reporting guard accepted direct raw reporter")
	}
}
func renewalViolations(name string, source []byte) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		driving := name != "run_once_renewal_events.go" || fn.Name.Name == "TryObserveAccepted"
		if !driving {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if fun.Name == "emitAcceptedRenewalObservation" {
					problems = append(problems, "synchronous sink emit on renewal driver")
				}
			case *ast.SelectorExpr:
				if fun.Sel.Name == "Deliver" || fun.Sel.Name == "emit" {
					problems = append(problems, "inline sink I/O in renewal acknowledgment path")
				}
			}
			return true
		})
		if fn.Name.Name == "TryObserveAccepted" {
			nonblocking := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if clause, ok := node.(*ast.CommClause); ok && clause.Comm == nil {
					nonblocking = true
				}
				return true
			})
			if !nonblocking {
				problems = append(problems, "renewal cue lacks nonblocking default")
			}
		}
	}
	return problems
}
func TestRunPathRenewalNoInlineSinkIO(t *testing.T) {
	for _, name := range []string{"run_once_renewal.go", "run_once_renewal_events.go", "loop_renewal.go", "lease_renewal.go", "workspace_renewal.go"} {
		source, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatal(err)
		}
		if problems := renewalViolations(name, source); len(problems) > 0 {
			t.Errorf("%s: %v", name, problems)
		}
	}
}
func TestRunPathRenewalGuardNegativeControl(t *testing.T) {
	source := []byte(`package worker;func inline(s interface{Deliver()}){s.Deliver()}`)
	if len(renewalViolations("lease_renewal.go", source)) == 0 {
		t.Fatal("renewal guard accepted inline delivery")
	}
}
