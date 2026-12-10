package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
)

type guardedEscalations struct {
	provider escalation.EscalationProvider
	check    func(string) error
}

func (p *guardedEscalations) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	if err := p.check("escalation access"); err != nil {
		return nil, err
	}
	return p.provider.ListPendingEscalations(ctx)
}
func (p *guardedEscalations) ResolveEscalation(ctx context.Context, id, answer, by string) (*escalation.Escalation, error) {
	if err := p.check("escalation access"); err != nil {
		return nil, err
	}
	return p.provider.ResolveEscalation(ctx, id, answer, by)
}
func (p *guardedEscalations) CountPendingEscalations(ctx context.Context) (int, error) {
	if err := p.check("escalation count"); err != nil {
		return 0, err
	}
	if counter, ok := p.provider.(escalation.PendingCountProvider); ok {
		return counter.CountPendingEscalations(ctx)
	}
	return 0, fmt.Errorf("escalation owner does not serve pending counts")
}
func (p *guardedEscalations) Close() error {
	if closer, ok := p.provider.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

type guardedWorkerLister struct {
	lister mcp.WorkerLister
	check  func(string) error
}

func (l *guardedWorkerLister) ListWorkers(ctx context.Context) ([]mcp.WorkerInfo, error) {
	if err := l.check("worker inventory"); err != nil {
		return nil, err
	}
	return l.lister.ListWorkers(ctx)
}
func (l *guardedWorkerLister) ListRows(ctx context.Context) ([]mcp.ListedWorkerRow, error) {
	if err := l.check("worker inventory"); err != nil {
		return nil, err
	}
	if rows, ok := l.lister.(mcp.RowLister); ok {
		return rows.ListRows(ctx)
	}
	infos, err := l.lister.ListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]mcp.ListedWorkerRow, 0, len(infos))
	for _, info := range infos {
		rows = append(rows, mcp.ListedWorkerRow{Info: info, Source: info.Source})
	}
	return rows, nil
}

// The lifecycle's opaque cached status has no error return. Hide it after
// invalidation; the tool entry and other lifecycle methods carry the refusal.
type guardedDispatchLifecycle struct {
	mcp.DispatchLifecycle
	router *plugin.ComponentRouter
}

func guardDispatchLifecycle(router *plugin.ComponentRouter) mcp.DispatchLifecycle {
	if router == nil {
		return nil
	}
	return &guardedDispatchLifecycle{DispatchLifecycle: pluginruntime.NewProtocolDispatchLifecycle(router), router: router}
}
func (l *guardedDispatchLifecycle) EscalatedState() string {
	if l.router.ValidateBindings("dispatch lifecycle") != nil {
		return ""
	}
	return l.DispatchLifecycle.EscalatedState()
}

type guardedDaemonEnqueuer struct {
	enqueuer mcp.TaskEnqueuer
	check    func(string) error
}

func (e *guardedDaemonEnqueuer) SubmitTask(ctx context.Context, req mcp.EnqueueRequest) error {
	if err := e.check("enqueue placement"); err != nil {
		return err
	}
	if err := dispatch.ValidatePoolExecution(ctx, e.enqueuer, req); err != nil {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: err}
	}
	return e.enqueuer.SubmitTask(ctx, req)
}

// ValidateRunContract preserves the owner restart latch before negotiating admission.
func (e *guardedDaemonEnqueuer) ValidateRunContract(ctx context.Context) error {
	if err := e.check("enqueue run contract"); err != nil {
		return err
	}
	provider, ok := e.enqueuer.(dispatch.RunContractProvider)
	if !ok {
		return fmt.Errorf("enqueue provider requires run_contract v1")
	}
	return provider.ValidateRunContract(ctx)
}

// ValidateExecutionContract checks the owner latch before touching its provider.
func (e *guardedDaemonEnqueuer) ValidateExecutionContract(ctx context.Context, req dispatch.EnqueueRequest) error {
	if err := e.check("enqueue execution contract"); err != nil {
		return err
	}
	return dispatch.ValidatePoolExecution(ctx, e.enqueuer, req)
}

// SubmissionDedupContract preserves the restart latch before touching any backend.
func (e *guardedDaemonEnqueuer) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	if err := e.check("enqueue dedup contract"); err != nil {
		return dispatch.SubmissionDedupAttestation{}, err
	}
	provider, ok := e.enqueuer.(dispatch.SubmissionDedupProvider)
	if !ok {
		return dispatch.SubmissionDedupAttestation{}, dispatch.ErrSubmissionDedupUnavailable
	}
	return provider.SubmissionDedupContract(ctx)
}

// WithInactiveNativeDecisionOwner composes only an explicitly requested profile.
// Ordinary daemon binding factories keep their legacy collaborators unchanged.
func WithInactiveNativeDecisionOwner(deps dispatch.Deps, invoke mcp.DaemonInvoke, check func(string) error) (dispatch.Deps, error) {
	if invoke == nil || check == nil {
		return deps, fmt.Errorf("pinned native decision owner required")
	}
	guarded := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if err := check(method); err != nil {
			return nil, err
		}
		return invoke(ctx, method, raw)
	}
	observer := mcp.NewProtocolDecisionObserver(guarded, deps.ProjectRoot)
	deps.EscalationProvider = observer
	deps.ValidateBindings = check
	return dispatch.WithNativeDecisionOwner(deps, mcp.NewProtocolDecisionBackend(guarded), observer.Backend)
}
