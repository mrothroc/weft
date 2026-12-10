package contextio

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"syscall"
	"testing"
	"time"
)

type resetFailureWriter struct {
	*os.File
	operations int
}

func (w *resetFailureWriter) SetWriteDeadline(deadline time.Time) error {
	w.operations++
	if w.operations == 2 {
		return os.ErrNoDeadline
	}
	return w.File.SetWriteDeadline(deadline)
}

func TestWritePreservesIOErrorWhenResetFails(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	_, started, err := Write(context.Background(), &resetFailureWriter{File: writer}, []byte("data"), nil)
	var deadline *DeadlineError
	if !started || !errors.Is(err, syscall.EPIPE) || !errors.As(err, &deadline) || deadline.Operation != "reset" {
		t.Fatalf("write must retain both I/O and reset failure: started=%t err=%v", started, err)
	}
}

// Cancel synchronously during the initial deadline operation so Write cannot
// reach its second context check before cancellation. The callback is joined by
// Write, so its effects can be inspected without timing or extra synchronization.
type cancelDeadlineWriter struct {
	requestDeadline time.Time
	cancel          context.CancelFunc
	failInterrupt   bool
	writes          int
	resets          int
}

func (w *cancelDeadlineWriter) SetWriteDeadline(deadline time.Time) error {
	switch {
	case deadline.Equal(w.requestDeadline):
		w.cancel()
	case deadline.IsZero():
		w.resets++
	case w.failInterrupt:
		return os.ErrNoDeadline
	}
	return nil
}

func (w *cancelDeadlineWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("unexpected write after cancellation")
}

func TestWriteCancellationAfterDeadlineStarted(t *testing.T) {
	for _, failInterrupt := range []bool{false, true} {
		name := "deadline_interrupt"
		if failInterrupt {
			name = "physical_interrupt"
		}
		t.Run(name, func(t *testing.T) {
			deadline := time.Now().Add(time.Hour)
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			w := &cancelDeadlineWriter{requestDeadline: deadline, cancel: cancel, failInterrupt: failInterrupt}
			interrupted := false
			n, started, err := Write(ctx, w, []byte("data"), func() { interrupted = true })
			if !started {
				t.Error("started=false after successful SetWriteDeadline; want true")
			}
			if n != 0 || !errors.Is(err, context.Canceled) {
				t.Errorf("canceled write: n=%d err=%v", n, err)
			}
			if interrupted != failInterrupt {
				t.Errorf("interruptFailure ran=%t; want %t", interrupted, failInterrupt)
			}
			if w.writes != 0 || w.resets != 1 {
				t.Errorf("writes=%d resets=%d; want 0 and 1", w.writes, w.resets)
			}
		})
	}
}

func TestWriteStartedReturnSourceGuard(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "write.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var write *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "Write" {
			write = fn
		}
	}
	if write == nil {
		t.Fatal("Write declaration missing")
	}
	first, ok := write.Body.List[0].(*ast.IfStmt)
	if !ok {
		t.Fatal("Write must check ctx.Err before affecting the writer")
	}
	check, ok := first.Init.(*ast.AssignStmt)
	if !ok || len(check.Rhs) != 1 {
		t.Fatal("first check must read ctx.Err")
	}
	call, ok := check.Rhs[0].(*ast.CallExpr)
	if !ok {
		t.Fatal("first check must call ctx.Err")
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		t.Fatal("first check must call ctx.Err")
	}
	receiver, ok := selector.X.(*ast.Ident)
	if !ok || receiver.Name != "ctx" || selector.Sel.Name != "Err" {
		t.Fatal("first check must call ctx.Err")
	}
	returns, untouched := 0, 0
	ast.Inspect(write.Body, func(node ast.Node) bool {
		if _, ok := node.(*ast.FuncLit); ok {
			return false
		}
		ret, ok := node.(*ast.ReturnStmt)
		if !ok {
			return true
		}
		returns++
		if len(ret.Results) != 3 {
			t.Error("Write return must explicitly report started")
			return true
		}
		started, ok := ret.Results[1].(*ast.Ident)
		if !ok {
			t.Error("started must be an explicit boolean")
			return true
		}
		want := "true"
		if ret.Pos() >= first.Body.Pos() && ret.End() <= first.Body.End() {
			want = "false"
			untouched++
		}
		if started.Name != want {
			t.Errorf("return started=%s; want %s (only the first ctx.Err refusal may report false)", started.Name, want)
		}
		return true
	})
	if returns == 0 || untouched != 1 {
		t.Fatalf("returns=%d untouched returns=%d; want exactly one initial refusal", returns, untouched)
	}
}
