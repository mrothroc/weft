package daemonproto

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func workerFrameTypes() []reflect.Type {
	return []reflect.Type{
		reflect.TypeFor[public.WorkerHoldWorkspaceRecoveryParams](), reflect.TypeFor[public.FleetWorkerAck](), reflect.TypeFor[public.FleetRenewalAck](),
		reflect.TypeFor[public.WorkerExecutionBinding](), reflect.TypeFor[public.WorkerRunStateContext](), reflect.TypeFor[public.WorkerRunStateParams](), reflect.TypeFor[public.WorkerRunStateResult](), reflect.TypeFor[public.WorkerLeaseResult](), reflect.TypeFor[WorkerResolveRunBindingResult](), reflect.TypeFor[LeaseTokenParams](), reflect.TypeFor[WorkerProgressParams](), reflect.TypeFor[WorkerOutputParams](), reflect.TypeFor[public.WorkerCompleteParams](), reflect.TypeFor[public.WorkerFailParams](), reflect.TypeFor[public.WorkerEscalateParams](), reflect.TypeFor[WorkerGateEvaluationParams](), reflect.TypeFor[LockParams](), reflect.TypeFor[BoundWorkerWorkflowStateParams](), reflect.TypeFor[WorkerArtifactParams](), reflect.TypeFor[WorkerArtifactResult](), reflect.TypeFor[WorkerArtifactInspectResult](),
	}
}
func TestWorkerRunFrameStructuralGuard(t *testing.T) {
	// The public package tests reflection and framing for its private DTO.
	inventory := map[string]bool{"renewalTransientWire": true}
	for _, typ := range workerFrameTypes() {
		inventory[typ.Name()] = true
		version, ok := typ.FieldByName("RunContractVersion")
		if !ok || strings.Split(version.Tag.Get("json"), ",")[0] != "run_contract_version" {
			t.Errorf("%s: run_binding frame lacks version", typ.Name())
		}
		if !typ.Implements(reflect.TypeFor[json.Marshaler]()) {
			t.Errorf("%s: run_binding frame bypasses shared version encoder", typ.Name())
		}
	}
	types := map[string]ast.Expr{}
	encoders := map[string]bool{}
	for _, dir := range []string{"../../../core/plugin/daemonproto", "."} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == "MarshalJSON" && f.Recv != nil {
					receiver := f.Recv.List[0].Type
					if pointer, ok := receiver.(*ast.StarExpr); ok {
						receiver = pointer.X
					}
					if name, ok := receiver.(*ast.Ident); ok {
						ast.Inspect(f.Body, func(node ast.Node) bool {
							if call, ok := node.(*ast.CallExpr); ok {
								if usesSharedWorkerFrameEncoder(call.Fun) {
									encoders[name.Name] = true
								}
							}
							return true
						})
					}
				}
				g, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range g.Specs {
					if s, ok := spec.(*ast.TypeSpec); ok {
						types[s.Name.Name] = s.Type
					}
				}
			}
		}
	}
	for name := range inventory {
		if !encoders[name] {
			t.Errorf("%s: frame must declare its own shared encoder; a promoted binding marshaler drops payload", name)
		}
	}
	var carries func(ast.Expr, map[string]bool) bool
	carries = func(expr ast.Expr, seen map[string]bool) bool {
		switch x := expr.(type) {
		case *ast.StarExpr:
			return carries(x.X, seen)
		case *ast.SelectorExpr:
			return x.Sel.Name == "WorkerExecutionBinding" && carries(x.Sel, seen)
		case *ast.Ident:
			if seen[x.Name] {
				return false
			}
			seen[x.Name] = true
			return carries(types[x.Name], seen)
		case *ast.StructType:
			for _, field := range x.Fields.List {
				if len(field.Names) == 0 && carries(field.Type, seen) {
					return true
				}
				if field.Tag != nil && strings.Contains(field.Tag.Value, `json:"run_binding`) {
					e := field.Type
					if p, ok := e.(*ast.StarExpr); ok {
						e = p.X
					}
					if s, ok := e.(*ast.SelectorExpr); ok && s.Sel.Name == "RunBinding" {
						return true
					}
				}
			}
		}
		return false
	}
	for name, expr := range types {
		if carries(expr, map[string]bool{}) {
			if _, ok := inventory[name]; !ok {
				t.Errorf("new run_binding frame %s lacks reflected encoding audit", name)
			}
		}
	}
}

func usesSharedWorkerFrameEncoder(expr ast.Expr) bool {
	switch name := expr.(type) {
	case *ast.Ident:
		return name.Name == "MarshalWorkerRunFrame"
	case *ast.SelectorExpr:
		return name.Sel.Name == "MarshalWorkerRunFrame"
	default:
		return false
	}
}
