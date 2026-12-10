package projectcensus

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestProjectCensusNameGate(t *testing.T) {
	for _, tc := range []struct {
		name, exe, argv0, message string
		want                      bool
	}{
		{"exe", "/outside/weft-component", "/ordinary/other", "deleted weft-named executable admitted", true},
		{"argv0", "/ordinary/other", "/outside/weft-component", "weft-named argv0 admitted", true},
		{"miss", "/ordinary/other", "/ordinary/other", "ordinary deleted basename refused", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			names := []string{"weft-component"}
			got := projectDeletedNameHit(tc.exe, tc.argv0, names)
			if got != tc.want {
				t.Fatal(tc.message)
			}
			err := projectRefuseDeletedName(912, tc.exe, tc.argv0, names)
			if (err != nil) != tc.want {
				t.Fatal(tc.message)
			}
			if err != nil {
				var refusal *transport.ProtocolError
				if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "pid=912") {
					t.Fatal("name refusal lost pid", err)
				}
			}
		})
	}
	if !projectNameMatches("WEFT", []string{"weft"}) || projectNameMatches("weft-ſ", []string{"weft-s"}) {
		t.Fatal("name equivalence exceeds ASCII denial rule")
	}
}

func TestProjectCensusLocationGate(t *testing.T) {
	for _, tc := range []struct {
		name      string
		exe, argv bool
		message   string
	}{
		{"exe", true, false, "non-weft argv0 spoof admitted weft exe"}, {"argv0", false, true, "weft argv0 spoof admitted"}, {"none", false, false, "ordinary outside location refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			exe, argv0 := "/outside/image", "/outside/argv0"
			contains := func(_ context.Context, path string) (bool, error) {
				calls = append(calls, path)
				if path == exe {
					return tc.exe, nil
				}
				if path == argv0 {
					return tc.argv, nil
				}
				t.Fatal("unexpected lookup", path)
				return false, nil
			}
			err := projectRefuseDeletedLocation(t.Context(), 912, exe, argv0, contains)
			if (err != nil) != (tc.exe || tc.argv) {
				t.Fatalf("deleted weft location admitted: %s: %v", tc.message, err)
			}
			if len(calls) != 2 {
				t.Fatal("location evidence omitted", calls)
			}
		})
	}
}

func TestProjectCensusLocationInputRefusals(t *testing.T) {
	for _, argv := range []string{"", "relative", "/outside/trailing/"} {
		err := projectRefuseDeletedLocation(t.Context(), 912, "/outside/exe", argv, func(context.Context, string) (bool, error) { return false, nil })
		if err == nil {
			t.Fatal("ambiguous advisory created admission", fmt.Sprintf("%q", argv))
		}
	}
}

func TestProjectCensusNameComposition(t *testing.T) {
	_, here, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source unavailable")
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(filepath.Dir(here), "project_census.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "projectRefuseDeletedName" {
			continue
		}
		found = true
		if len(fn.Body.List) != 2 {
			t.Fatal("name gate is not refusal-only")
		}
		gate, ok := fn.Body.List[0].(*ast.IfStmt)
		if !ok || len(gate.Body.List) != 1 {
			t.Fatal("name gate has extra effects")
		}
		condition, ok := gate.Cond.(*ast.CallExpr)
		if !ok {
			t.Fatal("name gate lost predicate")
		}
		predicate, ok := condition.Fun.(*ast.Ident)
		if !ok || predicate.Name != "projectDeletedNameHit" {
			t.Fatal("name gate replaced identity rule")
		}
		result, ok := gate.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(result.Results) != 1 {
			t.Fatal("name gate does not return refusal")
		}
		call, ok := result.Results[0].(*ast.CallExpr)
		if !ok {
			t.Fatal("name gate lost typed refusal")
		}
		target, ok := call.Fun.(*ast.Ident)
		if !ok || target.Name != "projectUnprovenPID" {
			t.Fatal("name gate has an authority effect")
		}
		miss, ok := fn.Body.List[1].(*ast.ReturnStmt)
		if !ok || len(miss.Results) != 1 {
			t.Fatal("name miss became classification")
		}
		value, ok := miss.Results[0].(*ast.Ident)
		if !ok || value.Name != "nil" {
			t.Fatal("name miss became admission")
		}
	}
	if !found {
		t.Fatal("name refusal composition absent")
	}
}

func TestProjectCensusLinuxDeletedSuffix(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux recorded-exe suffix policy")
	}
	if !projectDeletedNameHit("/outside/weft-component (deleted)", "/ordinary/argv", []string{"weft-component"}) {
		t.Fatal("Linux deleted basename lost")
	}
	var calls []string
	err := projectRefuseDeletedLocation(t.Context(), 912, "/protected/image (deleted)", "/ordinary/argv", func(_ context.Context, path string) (bool, error) {
		calls = append(calls, path)
		return path == "/protected/image", nil
	})
	if err == nil || !slices.Contains(calls, "/protected/image") {
		t.Fatal("Linux deleted location lost", calls, err)
	}
}
