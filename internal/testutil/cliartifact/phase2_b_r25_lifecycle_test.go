//go:build unix

package cliartifact

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"
)

func bR25NoLateKill(raw []byte, refusalControl bool) error {
	f, err := parser.ParseFile(token.NewFileSet(), "r25.go", raw, 0)
	if err != nil {
		return err
	}
	for _, imp := range f.Imports {
		if imp.Name != nil && imp.Name.Name == "." {
			return fmt.Errorf("r25_refused: dot import on lifecycle path")
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if fn.Name.Name == "bR25Observed" || fn.Name.Name == "testBR25ReapedRefusal" {
			if err := bR25ModelledBindings(fn); err != nil {
				return err
			}
		}
		var wait, additionCheck, write token.Pos
		waits := 0
		engine := false
		var violation error
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "Kill" {
					violation = fmt.Errorf("r25_refused: raw or late Kill in %s", fn.Name.Name)
				}
				if fn.Name.Name == "bR25Observed" && sel.Sel.Name == "Cancel" {
					violation = fmt.Errorf("r25_refused: explicit Cancel on observed path")
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "bR25CheckFixtureAdditions" {
				additionCheck = call.Pos()
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "WaitObserved" {
				wait = call.Pos()
				waits++
			}
			if sel.Sel.Name == "WriteFile" && write == token.NoPos {
				write = call.Pos()
			}
			if sel.Sel.Name == "ConfigureCommand" && len(call.Args) == 2 {
				if policy, ok := call.Args[1].(*ast.SelectorExpr); ok && policy.Sel.Name == "EngineTermination" {
					engine = true
				}
			}
			if sel.Sel.Name == "Kill" {
				violation = fmt.Errorf("r25_refused: raw or late Kill in %s", fn.Name.Name)
			}
			if sel.Sel.Name == "Cancel" && wait != token.NoPos && call.Pos() > wait && (!refusalControl || fn.Name.Name != "testBR25ReapedRefusal") {
				violation = fmt.Errorf("r25_refused: Cancel after Wait in %s", fn.Name.Name)
			}
			return true
		})
		if violation != nil {
			return violation
		}
		if fn.Name.Name == "bR25OwnerRun" && (additionCheck == token.NoPos || write == token.NoPos || additionCheck > write) {
			return fmt.Errorf("r25_refused: additions not checked before overlay emission")
		}
		if fn.Name.Name == "bR25Observed" {
			if !engine || waits != 1 {
				return fmt.Errorf("r25_refused: missing guarded single join")
			}

			if fn.Type.Results == nil || len(fn.Type.Results.List) == 0 {
				return fmt.Errorf("r25_refused: observed error is not last")
			}
			list := fn.Type.Results.List
			id, ok := list[len(list)-1].Type.(*ast.Ident)
			if !ok || id.Name != "error" {
				return fmt.Errorf("r25_refused: observed error is not last")
			}
		}
		if fn.Name.Name == "bR25Observed" || fn.Name.Name == "testBR25ReapedRefusal" {
			if err := bR25ClosedLifecycle(f, fn, refusalControl); err != nil {
				return err
			}
		}
	}
	return nil
}
func testBR25Lifecycle(t *testing.T) {
	t.Run("closed_allowlist", testBR25Closed)
	t.Run("unsupported_bindings", testBR25UnsupportedBindings)
	t.Run("path", func(t *testing.T) {
		dir := RepositoryPath("internal/testutil/cliartifact")
		owned, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owned.Close() }()
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !strings.HasPrefix(f.Name(), "phase2_b_r25") || !strings.HasSuffix(f.Name(), ".go") {
				continue
			}
			raw, err := owned.ReadFile(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			if err = bR25NoLateKill(raw, f.Name() == "phase2_b_r25_bounds_unix_test.go"); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("copies", func(t *testing.T) {
		dir := t.TempDir()
		owned, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owned.Close() }()
		for _, tc := range []struct{ body, want string }{
			{"", ""},
			{`syscall.Kill(-pid,sig)`, "raw or late Kill"},
			{`unix.Kill(-pid,sig)`, "raw or late Kill"},
			{`execproc.WaitObserved(ctx,cmd);cmd.Process.Kill()`, "raw or late Kill"},
			{`execproc.WaitObserved(ctx,cmd);cmd.Cancel()`, "Cancel after Wait"},
		} {
			const name = "lifecycle.go"
			if err := owned.WriteFile(name, []byte("package p\nfunc f(){"+tc.body+"}"), 0600); err != nil {
				t.Fatal(err)
			}
			raw, err := owned.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			err = bR25NoLateKill(raw, false)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("accepted source refused: %v", err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%q: want %q, got %v", tc.body, tc.want, err)
			}
			t.Log("WATCHED", err)
		}
	})
	t.Run("error_last", func(t *testing.T) {
		raw := []byte(`package p
 func bR25Observed()(int,error,int){execproc.ConfigureCommand(cmd,execproc.EngineTermination);execproc.WaitObserved(ctx,cmd);return 0,nil,0}`)
		err := bR25NoLateKill(raw, false)
		if err == nil || err.Error() != "r25_refused: observed error is not last" {
			t.Fatalf("error order admitted: %v", err)
		}
		t.Log("WATCHED", err)
	})

	t.Run("bounds", func(t *testing.T) {
		for _, limit := range []time.Duration{180 * time.Second, 170 * time.Second, 1500 * time.Millisecond} {
			if err := bR25EngineBounds(limit); err != nil {
				t.Fatalf("accepted bound refused at %s: %v", limit, err)
			}
		}
		for _, tc := range []struct {
			name                 string
			grace, wait, cliWait time.Duration
			want                 string
		}{
			{"3s", time.Second, 2 * time.Second, 5 * time.Second, "r25_refused: engine allowance drift"},
			{"5s", time.Second, 4 * time.Second, 5 * time.Second, "r25_refused: engine allowance drift"},
			{"floor", time.Second, time.Second, 5 * time.Second, "r25_refused: CLIWaitDelay floor triggered"},
			{"floor_even_at_4s", time.Second, time.Second, 3 * time.Second, "r25_refused: CLIWaitDelay floor triggered"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := bR25CheckEngineAllowance(tc.grace, tc.wait, tc.cliWait)
				if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
					t.Fatalf("drift admitted or wrong refusal: want %q, got %v", tc.want, err)
				}
				t.Log("WATCHED", err)
			})
		}
	})
}
