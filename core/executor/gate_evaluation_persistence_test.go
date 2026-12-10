package executor

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type persistenceRecorder struct {
	stubTaskSource
	calls     int
	received  GateEvaluationRecord
	ctx       context.Context
	err       error
	committed []GateEvaluationRecord
}

func (s *persistenceRecorder) RecordGateEvaluation(ctx context.Context, record GateEvaluationRecord) error {
	s.calls++
	s.ctx, s.received = ctx, record
	s.committed = append(s.committed, record)
	return s.err
}

func TestPersistGateEvaluation(t *testing.T) {
	evaluator := errors.New("evaluator cause")
	writer := errors.New("writer cause")
	for _, cause := range []error{nil, evaluator} {
		for _, mode := range []string{"acknowledged", "missing", "uncertain", "wrapped_progress", "wrapped_loss"} {
			t.Run(fmt.Sprintf("cause=%v/%s", cause != nil, mode), func(t *testing.T) {
				type valueKey struct{}
				ctx, cancel := context.WithDeadline(context.WithValue(context.Background(), valueKey{}, "context-value"), time.Now().Add(time.Minute))
				defer cancel()
				s := &persistenceRecorder{}
				switch mode {
				case "uncertain":
					s.err = writer
				case "wrapped_progress":
					s.err = &ProgressReportError{Err: writer}
				case "wrapped_loss":
					s.err = &LeaseLostError{Err: writer}
				}
				var source TaskSource = s
				if mode == "missing" {
					source = struct{ TaskSource }{s}
				}
				record := GateEvaluationRecord{SchemaVersion: 1, EvaluationID: "evaluation", TaskID: "opaque-key", Engine: "engine", Model: "model", FromState: "from", ToState: "to", GateName: "gate", Attempt: 3, Outcome: "rejected", PolicyAction: "none", Violations: []gate.Violation{{Type: "quality", Description: "evidence"}}}
				err := PersistGateEvaluation(ctx, source, record, cause)
				if mode == "acknowledged" {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					var recovery *GateEvaluationRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatalf("want GateEvaluationRecoveryError, got %v", err)
					}
					if cause != nil && !errors.Is(err, cause) {
						t.Errorf("lost evaluator cause: %v", err)
					}
					if s.err != nil && (!errors.Is(err, writer) || !errors.Is(err, s.err)) {
						t.Errorf("lost recorder cause: %v", err)
					}
					if mode == "wrapped_progress" {
						var found *ProgressReportError
						if !errors.As(err, &found) {
							t.Error("lost structured progress cause")
						}
					}
					if mode == "wrapped_loss" {
						var found *LeaseLostError
						if !errors.As(err, &found) {
							t.Error("lost structured loss cause")
						}
					}
				}
				wantCalls := 1
				if mode == "missing" {
					wantCalls = 0
				}
				if s.calls != wantCalls {
					t.Errorf("write calls = %d want %d", s.calls, wantCalls)
				}
				if wantCalls != 0 && (s.ctx != ctx || !reflect.DeepEqual(s.received, record)) {
					t.Errorf("changed context or record: ctx=%v record=%+v", s.ctx, s.received)
				}
				if s.completed || s.failed || s.escalated {
					t.Error("persistence submitted a terminal report")
				}
			})
		}
	}
	t.Run("canceled context retained", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s := &persistenceRecorder{err: context.Canceled}
		err := PersistGateEvaluation(ctx, s, GateEvaluationRecord{TaskID: "opaque-key"}, nil)
		if s.ctx != ctx || s.ctx.Err() != context.Canceled || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation replaced: %v", err)
		}
	})
}

func TestProvisionOptsFromLeaseOwnershipComment(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "provision_opts.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "ProvisionOptsFromLease" {
			continue
		}
		comment := fn.Doc.Text()
		for _, text := range []string{"sole TaskContract-to-ProvisionOpts projection", "RunnerRuntime", "WorkflowRunner", "does not acquire or validate lease authority"} {
			if !strings.Contains(comment, text) {
				t.Errorf("projection ownership comment missing %q", text)
			}
		}
		return
	}
	t.Fatal("ProvisionOptsFromLease declaration missing")
}

// Direct member calls in executor/worker production source are covered. Function
// values and alias/data-flow resolution are outside this source guard's reach.
func TestCoreRunnerAuditWritesUseSharedPersistence(t *testing.T) {
	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	sources := map[string]string{}
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || (!strings.HasPrefix(path, "executor/") && !strings.HasPrefix(path, "worker/")) {
			return nil
		}
		data, err := fs.ReadFile(root.FS(), path)
		if err != nil {
			return err
		}
		sources[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range auditPersistenceProblems(sources) {
		t.Error(problem)
	}
	good := map[string]string{
		"executor/gate_evaluation.go": "package executor; func PersistGateEvaluation() { source.RecordGateEvaluation() }",
		"worker/lease_guard.go":       "package worker; func (s *guardedAudit) RecordGateEvaluation() { s.recorder.RecordGateEvaluation() }",
		"executor/event_legacy.go":    "package executor; func (s *LegacyEventSink) Deliver() { audit.RecordGateEvaluation() }",
	}
	t.Run("positive control", func(t *testing.T) {
		if problems := auditPersistenceProblems(good); len(problems) != 0 {
			t.Fatal(problems)
		}
	})
	t.Run("direct runner bypass", func(t *testing.T) {
		input := map[string]string{}
		for path, source := range good {
			input[path] = source
		}
		input["worker/workflow.go"] = "package worker; func bypass() { source.RecordGateEvaluation() }"
		if !strings.Contains(strings.Join(auditPersistenceProblems(input), "\n"), "direct runner audit write must use PersistGateEvaluation") {
			t.Fatal("direct bypass escaped guard")
		}
	})
	t.Run("empty corpus", func(t *testing.T) {
		if len(auditPersistenceProblems(nil)) == 0 {
			t.Fatal("empty corpus escaped guard")
		}
	})
}

func auditPersistenceProblems(sources map[string]string) []string {
	allowed := map[string]int{"executor/gate_evaluation.go:PersistGateEvaluation": 0, "worker/lease_guard.go:guardedAudit.RecordGateEvaluation": 0, "executor/event_legacy.go:LegacyEventSink.Deliver": 0}
	var problems []string
	for path, source := range sources {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, source, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil {
				receiver := fn.Recv.List[0].Type
				if star, ok := receiver.(*ast.StarExpr); ok {
					receiver = star.X
				}
				if id, ok := receiver.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
			}
			key := path + ":" + name
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "RecordGateEvaluation" {
					return true
				}
				if _, ok := allowed[key]; ok {
					allowed[key]++
				} else {
					problems = append(problems, fmt.Sprintf("%s: direct runner audit write must use PersistGateEvaluation", fset.Position(call.Pos())))
				}
				return true
			})
		}
	}
	for key, count := range allowed {
		if count != 1 {
			problems = append(problems, fmt.Sprintf("%s direct writes = %d want 1", key, count))
		}
	}
	return problems
}
