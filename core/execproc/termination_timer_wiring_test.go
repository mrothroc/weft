package execproc

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestTerminationTimerProductionWiring(t *testing.T) {
	fset := token.NewFileSet()
	const owner = "term-grace"
	var defaults, ownerReads, graceCalls, killBoundCalls, launchCalls int
	for _, path := range []string{"termination.go", "execproc.go", "execproc_unix.go", "execproc_other.go"} {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ctor := path == "termination.go" && fn.Recv == nil && fn.Name.Name == "newTerminationController"
			stop := path == "termination.go" && fn.Recv != nil && fn.Name.Name == "stop"
			// The post-KILL quiescence proof is bounded by one more grace arm.
			killBound := path == "termination.go" && fn.Recv != nil && fn.Name.Name == "quiescentAfterKill"
			var grace *ast.SelectorExpr
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.KeyValueExpr:
					if terminationTimerIdent(x.Key, "timer") {
						if !ctor || !terminationTimerIdent(x.Value, "timer") {
							t.Errorf("%s: timer assignment outside constructor default", fset.Position(x.Pos()))
						}
						defaults++
					}
				case *ast.CallExpr:
					if ctor && terminationTimerIdent(x.Fun, "TimeoutSourceFromContext") && len(x.Args) == 2 {
						tag, ok := x.Args[1].(*ast.BasicLit)
						if ok && tag.Value == `"`+owner+`"` {
							ownerReads++
						}
					}
					if path == "execproc.go" && fn.Name.Name == "Run" && terminationTimerIdent(x.Fun, "configureRunCommand") &&
						len(x.Args) == 3 && terminationTimerIdent(x.Args[0], "runCtx") {
						launchCalls++
					}
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (stop || killBound) && terminationTimerIdent(sel.X, "c") &&
						sel.Sel.Name == "timer" && len(x.Args) == 1 && terminationTimerIdent(x.Args[0], "EngineTerminationGrace") {
						grace = sel
						if stop {
							graceCalls++
						} else {
							killBoundCalls++
						}
					}
				case *ast.SelectorExpr:
					if terminationTimerIdent(x.X, "c") && x.Sel.Name == "timer" && x != grace {
						t.Errorf("%s: timer reference outside exact TERM grace wait", fset.Position(x.Pos()))
					}
				}
				return true
			})
		}
	}
	if defaults != 1 || ownerReads != 1 || graceCalls != 1 || killBoundCalls != 1 || launchCalls != 1 {
		t.Errorf("TERM grace wiring: constructor assignments=%d owner reads=%d grace calls=%d post-KILL proof bounds=%d run context routes=%d; want one of each",
			defaults, ownerReads, graceCalls, killBoundCalls, launchCalls)
	}
}

func terminationTimerIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func TestTerminationOwnedGraceKeepsEqualDurationOwnersDistinct(t *testing.T) {
	renewal, grace := make(chan struct{}), make(chan struct{})
	armed := make(chan TimeoutArm, 2)
	ctx := WithTimeoutSource(t.Context(), nil, func(arm TimeoutArm) <-chan struct{} {
		armed <- arm
		if arm.Owner == "worker-renewal-tick" {
			return renewal
		}
		if arm.Owner == "term-grace" {
			return grace
		}
		t.Errorf("unexpected cancellation owner: %+v", arm)
		return nil
	})
	cmd := exec.CommandContext(ctx, "unused")
	cmd.Process = &os.Process{Pid: 42}
	phases := make(chan terminationPhase, 2)
	c := newTerminationController(cmd, func(phase terminationPhase) (bool, error) {
		phases <- phase
		return true, nil
	}, ctx)
	c.proof = func(context.Context, *exec.Cmd) bool { return false }
	tick := TimeoutSourceFromContext(ctx, "worker-renewal-tick")(time.Second)
	want := TimeoutArm{Owner: "worker-renewal-tick", Duration: time.Second}
	if got := <-armed; got != want {
		t.Fatalf("renewal arm=%+v want %+v", got, want)
	}
	done := make(chan error, 1)
	go func() { _, err := c.stop(); done <- err }()
	var released sync.Once
	joined := false
	defer func() {
		close(renewal)
		released.Do(func() { close(grace) })
		if !joined {
			<-done
		}
	}()
	select {
	case got := <-armed:
		if got.Owner != "term-grace" || got.Duration != EngineTerminationGrace {
			t.Fatalf("TERM grace armed the wrong owner: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("TERM grace did not arm")
	}
	if phase := <-phases; phase != terminationTerm {
		t.Fatalf("TERM grace was armed before TERM: phase=%v", phase)
	}
	select {
	case <-phases:
		t.Fatal("KILL ran before the grace release")
	case <-tick:
		t.Fatal("TERM grace fired the equal-duration renewal")
	default:
	}
	released.Do(func() { close(grace) })
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("termination did not join after the grace signal")
	}
	select {
	case phase := <-phases:
		if phase != terminationKill {
			t.Fatalf("grace released the wrong phase: %v", phase)
		}
	default:
		t.Fatal("live group was not sent KILL after grace")
	}
	select {
	case <-tick:
		t.Fatal("TERM grace fired the equal-duration renewal")
	default:
	}
}
