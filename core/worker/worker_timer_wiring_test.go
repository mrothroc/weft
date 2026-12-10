package worker

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

func TestWorkerTimerProductionWiring(t *testing.T) {
	type pin struct {
		file, constructor, owner, value string
		defaults, ownerUses             int
	}
	pins := map[string]*pin{
		"heartbeatTicker": {file: "loop.go", constructor: "NewWorkerLoop", owner: "heartbeatLoop", value: "newWorkerTicker"},
		"renewalTicker":   {file: "run_once.go", constructor: "NewRunOnceExecutor", owner: "RunOnce", value: "newWorkerTicker"},
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	watchdog := map[string]int{"now": 0, "requestContext": 0, "schedule": 0}
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			uses := make(map[*ast.SelectorExpr]bool)
			ast.Inspect(decl, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.CompositeLit:
					id, ok := n.Type.(*ast.Ident)
					if !ok || id.Name != "renewalController" {
						break
					}
					for _, elem := range n.Elts {
						kv, ok := elem.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						key, ok := kv.Key.(*ast.Ident)
						if !ok {
							continue
						}
						if _, tracked := watchdog[key.Name]; tracked {
							value, _ := kv.Value.(*ast.Ident)
							if name != "lease_renewal.go" || fn == nil || fn.Name.Name != "newRenewalController" ||
								value == nil || value.Name != key.Name {
								t.Errorf("%s: %s must be wired in the renewal constructor", fset.Position(kv.Pos()), key.Name)
							}
							watchdog[key.Name]++
						}
					}
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						receiver, _ := sel.X.(*ast.Ident)
						if _, tracked := watchdog[sel.Sel.Name]; tracked && receiver != nil && (receiver.Name == "c" || receiver.Name == "controller") {
							t.Errorf("%s: renewal %s reassigned after construction", fset.Position(sel.Pos()), sel.Sel.Name)
						}
					}
				case *ast.KeyValueExpr:
					key, ok := n.Key.(*ast.Ident)
					if !ok || pins[key.Name] == nil {
						break
					}
					p := pins[key.Name]
					value, ok := n.Value.(*ast.Ident)
					if name != p.file || fn == nil || fn.Name.Name != p.constructor || !ok || value.Name != p.value {
						t.Errorf("%s: %s must use the real default in %s", fset.Position(n.Pos()), key.Name, p.constructor)
						break
					}
					p.defaults++
				case *ast.CallExpr:
					for _, expr := range append([]ast.Expr{n.Fun}, n.Args...) {
						if sel, ok := expr.(*ast.SelectorExpr); ok {
							if p := pins[sel.Sel.Name]; p != nil && name == p.file && fn != nil && fn.Name.Name == p.owner {
								uses[sel] = true
							}
						}
					}
				case *ast.SelectorExpr:
					if p := pins[n.Sel.Name]; p != nil {
						if !uses[n] {
							t.Errorf("%s: %s reference outside timer owner", fset.Position(n.Pos()), n.Sel.Name)
							break
						}
						p.ownerUses++
					}
				}
				return true
			})
		}
	}
	for field, p := range pins {
		if p.defaults != 1 || p.ownerUses != 1 {
			t.Errorf("%s: got %d defaults and %d owner uses, want one of each", field, p.defaults, p.ownerUses)
		}
	}
	for field, count := range watchdog {
		if count != 1 {
			t.Errorf("renewal %s constructor assignments=%d, want one", field, count)
		}
	}
}

func TestOwnedConfirmedWatchdogUsesSameRequestCutoff(t *testing.T) {
	fired := make(chan struct{})
	var arms []execproc.TimeoutArm
	parent := execproc.WithTimeoutSource(t.Context(), nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		arms = append(arms, arm)
		return fired
	})
	ref := executor.LeaseRef{Token: "fixture", Generation: "1"}
	h := newLeaseHandle(parent, executor.LeaseBinding{ExecutionID: "watchdog-subject", TaskID: "task", Lease: ref}, nil, nil)
	defer h.Retire()
	c := newRenewalController(h, renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := time.Now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Second)}, nil
	}), time.Second)
	defer c.stop()
	if err := c.admit(time.Second, false); err != nil {
		t.Fatal(err)
	}
	if len(arms) != 1 || arms[0].Owner != "worker-watchdog" || arms[0].Instance != "watchdog-subject" ||
		arms[0].Duration <= 0 || arms[0].Duration >= time.Second {
		t.Fatalf("watchdog arm: %+v", arms)
	}
	request, join := c.requestContext(h.Context(), c.deadline)
	defer join()
	d, ok := request.Deadline()
	if !ok || !d.Equal(c.deadline) || request.Err() != nil {
		t.Fatalf("request deadline=%s confirmed=%s err=%v", d, c.deadline, request.Err())
	}
	start := time.Now()
	close(fired)
	select {
	case <-request.Done():
	case <-time.After(time.Second):
		t.Fatal("request failed to receive the watchdog expiry")
	}
	if request.Err() != context.DeadlineExceeded || context.Cause(request) != context.DeadlineExceeded || !c.now().Equal(d) {
		t.Fatalf("watchdog and request separated: err=%v cause=%v logical=%s deadline=%s", request.Err(), context.Cause(request), c.now(), d)
	}
	select {
	case <-h.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("watchdog failed to retire the acquisition")
	}
	t.Logf("watchdog matched request deadline and joined lease expiry in %s", time.Since(start))
}

func TestRunRoutesOwnedHeartbeatTimerToDetachedLoop(t *testing.T) {
	type callerValue struct{}
	script := &registrationScript{answers: []error{nil}, answered: make(chan int, 1)}
	lifecycle := &heartbeatTimerLifecycle{registrationScript: script, heartbeats: make(chan context.Context, 1)}
	queue := registrationIdleQueue{polled: make(chan struct{}, 1)}
	loop := NewWorkerLoop(queue, &wfMockBackend{}, lifecycle, nil, nil, nil, WorkerIdentity{WorkerID: "worker"}, 1, time.Hour, time.Hour)
	armed := make(chan execproc.TimeoutArm, 1)
	pulse := make(chan struct{}, 1)
	parent := context.WithValue(t.Context(), callerValue{}, "request only")
	parent = execproc.WithTimeoutSource(parent, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		armed <- arm
		return pulse
	})
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = loop.Run(ctx)
	}()
	defer func() { cancel(); registrationAwait(t, done, "worker shutdown") }()
	registrationAwait(t, queue.polled, "registered worker reached its poll loop")
	select {
	case arm := <-armed:
		if arm != (execproc.TimeoutArm{Owner: "worker-heartbeat", Duration: time.Hour}) {
			t.Fatalf("unmatched heartbeat arm: %+v", arm)
		}
	case <-done:
		t.Fatalf("worker exited before arming heartbeat: %v", runErr)
	case <-time.After(time.Second):
		t.Fatal("registered worker lost its owned heartbeat arm across context detachment")
	}
	pulse <- struct{}{}
	hbCtx := registrationAwait(t, lifecycle.heartbeats, "heartbeat after owned pulse")
	if hbCtx.Value(callerValue{}) != nil || execproc.TimeoutSourceFromContext(hbCtx, "worker-heartbeat") != nil {
		t.Fatal("heartbeat RPC inherited caller values along with the timer")
	}
}

type heartbeatTimerLifecycle struct {
	*registrationScript
	heartbeats chan context.Context
}

func (l *heartbeatTimerLifecycle) Heartbeat(ctx context.Context) (HeartbeatResponse, error) {
	l.heartbeats <- ctx
	return HeartbeatResponse{OK: true}, nil
}
