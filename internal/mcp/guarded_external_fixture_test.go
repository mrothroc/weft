package mcp_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync"
	"sync/atomic"
	"wefthq.dev/weft/internal/executor"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/testutil/receiptprovider/adapter/observations"
)

// Fixture adapters only bridge existing effect hooks to the shared ledger.
// All reservation, receipt, fencing and replay state lives in receiptprovider.
type guardedExternalFixture struct {
	once         sync.Once
	provider     *receiptprovider.Provider
	hooks        receiptprovider.Hooks
	enqueues     int
	guardedCalls atomic.Int32
	reads        int
	lostKind     string
	lostCause    error
	lastKind     string
}

func (g *guardedExternalFixture) bind(submit func(context.Context, mcp.EnqueueRequest) error) (daemonproto.DispatchLifecycleBackend, error) {
	g.once.Do(func() {
		hooks := g.hooks
		hooks.Submit = observations.Submit(submit, observations.SubmitOptions[mcp.EnqueueRequest]{Before: func() { g.enqueues++ }, Decorate: func(r *mcp.EnqueueRequest, namespace string) { r.ExpectedDedupNamespaceID = namespace }})
		apply := hooks.Apply
		hooks.Apply = func(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams) error {
			g.lastKind = p.Command.Kind
			if apply != nil {
				return apply(ctx, p)
			}
			return nil
		}
		after := hooks.After
		hooks.After = func(ctx context.Context, method string) error {
			if method == daemonproto.MethodDispatchLifecycleRead {
				g.reads++
			}
			if g.lostKind != "" && (method == daemonproto.MethodDispatchLifecycleApply && g.lastKind == g.lostKind || method == hostproto.MethodEnqueue && g.lostKind == "acceptance") {
				g.lostKind = ""
				return g.lostCause
			}
			if after != nil {
				return after(ctx, method)
			}
			return nil
		}
		g.provider = receiptprovider.New(hooks)
	})
	return dispatch.NewCheckedLifecycleBackend(g.provider), nil
}
func (g *guardedExternalFixture) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	g.guardedCalls.Add(1)
	return g.provider.SubmitGuarded(ctx, p)
}
func (g *guardedExternalFixture) SubmitDispatch(ctx context.Context, raw json.RawMessage) (hostproto.EnqueueResult, error) {
	g.guardedCalls.Add(1)
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return g.provider.SubmitGuarded(ctx, p)
}
func (g *guardedExternalFixture) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return dispatch.SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: g.provider.Namespace}, nil
}
func (q *mockEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}
func (q *enqueueTestEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}
func (q *recordingEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}
func (q *countingEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}
func (q *cancellingEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}
func (q *enqueueTestLocalQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(func(ctx context.Context, r mcp.EnqueueRequest) error {
		spec, err := dispatch.LocalQueueSpecFromRequest(r)
		if err != nil {
			return err
		}
		return q.Enqueue(ctx, spec)
	})
}

func (g *guardedExternalFixture) configureSessions(b mcp.WorkSessionBeginner) {
	if b == nil {
		return
	}
	g.hooks = observations.WithSessions(g.hooks, b.BeginWorkSession, b.EndWorkSession, observations.SessionOptions{Abandon: true, NilMessage: "fixture reservation returned no session"})
}

func newReceiptDaemonTool(reg *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) *mcp.DaemonTool {
	for _, q := range []mcp.TaskEnqueuer{deps.Enqueuer, deps.LocalEnqueuer} {
		if c, ok := q.(interface{ configureSessions(mcp.WorkSessionBeginner) }); ok {
			c.configureSessions(deps.WorkSessionBeginner)
		}
		if deps.DispatchDeps != nil {
			if c, ok := q.(interface{ configureLifecycle(mcp.DispatchLifecycle) }); ok {
				c.configureLifecycle(deps.DispatchDeps.Lifecycle)
			}
		}
	}
	if _, atomic := deps.EscalationProvider.(escalation.AtomicResolver); deps.EscalationProvider != nil && !atomic {
		deps.EscalationProvider = &receiptprovider.Escalations{Source: deps.EscalationProvider, Path: filepath.Join(deps.ProjectRoot, ".weft", "daemon.db")}
	}
	return mcp.NewDaemonToolWithDeps(reg, deps)
}

func (h *dispatchEffectJournal) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return h.bind(h.SubmitTask)
}

func (q settlementFaultQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.bind(q.SubmitTask)
}

func (g *guardedExternalFixture) configureLifecycle(l mcp.DispatchLifecycle) {
	if l == nil {
		return
	}
	g.hooks = observations.WithLifecycle(g.hooks, l)
}
