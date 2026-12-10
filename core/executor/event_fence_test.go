package executor

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEventSessionFenceEveryKind(t *testing.T) {
	kinds := []string{"lease_ack", "state_ack", "progress", "gate_evaluation", "gate_metrics", "terminal_outcome", "checkpoint_save", "checkpoint_clear", "workspace_disposition", "recovery_hold", "output_tail", "run_start", "placement", "dispatch_to_start_latency", "renewal_observation", "workspace_renewal_record", "run_state_mutation"}
	known := map[string]bool{}
	for _, kind := range kinds {
		known[kind] = true
	}
	paths, err := filepath.Glob("event_*.go")
	if err != nil {
		t.Fatal(err)
	}
	workerPaths, err := filepath.Glob("../worker/run_once*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range append(paths, workerPaths...) {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		check := func(expr ast.Expr) {
			if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				kind, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				if !known[kind] {
					t.Errorf("emitted event kind lacks fence arm: %s (%s)", kind, path)
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "emit" && len(n.Args) > 1 {
					check(n.Args[1])
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "Kind" {
					check(n.Value)
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Name == "kind" && i < len(n.Rhs) {
						check(n.Rhs[i])
					}
				}
			}
			return true
		})
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			binding := eventTestBinding()
			sink := &eventTestSink{}
			session, err := NewRunEventSession(binding, sink, 7)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := session.Deliver(t.Context(), RunEvent{Kind: kind, Payload: json.RawMessage(`{"observed":true}`)})
			if err != nil {
				t.Fatal(err)
			}
			if receipt.Event == nil || receipt.Event.RunID != binding.Run.RunID || receipt.Event.LeaseGeneration != binding.Lease.Generation || receipt.Event.Attempt != binding.Run.Attempt {
				t.Fatalf("event %s missing captured acquisition fence: %+v", kind, receipt)
			}
			if len(sink.events) != 1 || sink.events[0].RunID != binding.Run.RunID || sink.events[0].LeaseGeneration != binding.Lease.Generation {
				t.Fatal("physical sink did not receive the fence")
			}
		})
	}
}
