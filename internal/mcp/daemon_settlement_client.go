package mcp

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/escalation"
)

type ProtocolSettlementBackend struct{ invoke DaemonInvoke }

func callSettlement[T any](ctx context.Context, invoke DaemonInvoke, method string, p any) (T, error) {
	return callDaemonContract[T](ctx, invoke, method, p, daemonproto.DecodeDispatchSettlementRequest, daemonproto.DecodeDispatchSettlementResponse)
}
func (b *ProtocolSettlementBackend) Contract(ctx context.Context) (daemonproto.DispatchSettlementContractResult, error) {
	return callSettlement[daemonproto.DispatchSettlementContractResult](ctx, b.invoke, daemonproto.MethodDispatchSettlementContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
}
func (b *ProtocolSettlementBackend) ListPending(ctx context.Context, p daemonproto.DispatchSettlementPendingParams) (daemonproto.DispatchSettlementPendingResult, error) {
	return callSettlement[daemonproto.DispatchSettlementPendingResult](ctx, b.invoke, daemonproto.MethodEscalationListPending, p)
}
func (b *ProtocolSettlementBackend) Read(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (daemonproto.DispatchSettlementReadResult, error) {
	return callSettlement[daemonproto.DispatchSettlementReadResult](ctx, b.invoke, daemonproto.MethodDispatchSettlementRead, p)
}
func (b *ProtocolSettlementBackend) Apply(ctx context.Context, p daemonproto.DispatchSettlementApplyParams) (daemonproto.DispatchSettlementApplyResult, error) {
	return callSettlement[daemonproto.DispatchSettlementApplyResult](ctx, b.invoke, daemonproto.MethodDispatchSettlementApply, p)
}

// ProtocolEscalationProvider serves only the pinned remote owner's records.
// Its ordinary resolution method cannot emulate receipt-backed settlement.
type ProtocolEscalationProvider struct {
	invoke DaemonInvoke
	root   string
}

func NewProtocolEscalationProvider(invoke DaemonInvoke, root string) *ProtocolEscalationProvider {
	return &ProtocolEscalationProvider{invoke, root}
}
func (p *ProtocolEscalationProvider) Backend(ctx context.Context) (daemonproto.DispatchSettlementBackend, error) {
	b, _, err := p.backend(ctx)
	return b, err
}
func (p *ProtocolEscalationProvider) backend(ctx context.Context) (daemonproto.DispatchSettlementBackend, daemonproto.DispatchSettlementContractResult, error) {
	b := &ProtocolSettlementBackend{p.invoke}
	c, err := b.Contract(ctx)
	if err != nil {
		return nil, c, errors.Join(dispatcherrors.ErrAtomicResolutionUnavailable, dispatch.SafeLifecycleDiagnostic(err))
	}
	lifecycle, err := NewProtocolLifecycleBackend(p.invoke).Contract(ctx)
	if err != nil {
		return nil, c, errors.Join(dispatcherrors.ErrAtomicResolutionUnavailable, dispatch.SafeLifecycleDiagnostic(err))
	}
	if lifecycle.ProviderNamespace != c.ProviderNamespace {
		return nil, c, errors.Join(dispatcherrors.ErrAtomicResolutionUnavailable, dispatcherrors.ErrNamespace)
	}
	return b, c, nil
}
func (p *ProtocolEscalationProvider) PendingForTask(ctx context.Context, task string) ([]dispatch.RemoteEscalationContext, error) {
	b, c, err := p.backend(ctx)
	if err != nil {
		return nil, err
	}
	result, err := b.ListPending(ctx, daemonproto.DispatchSettlementPendingParams{Version: 1, ExpectedProviderNamespace: c.ProviderNamespace, RepoRoot: p.root, TaskID: task})
	if err != nil {
		return nil, dispatch.SafeLifecycleDiagnostic(err)
	}
	out := make([]dispatch.RemoteEscalationContext, 0, len(result.Escalations))
	for _, e := range result.Escalations {
		esc := &escalation.Escalation{ID: e.ID, TaskID: e.TaskID, Question: e.Question, Options: e.Options, Metadata: e.Metadata, CreatedAt: e.CreatedAt, ExecutorName: e.ExecutorName, ContextSummary: e.ContextSummary, WorktreePath: e.WorktreePath}
		out = append(out, dispatch.RemoteEscalationContext{Escalation: esc, Revision: e.Revision, Namespace: result.ProviderNamespace})
	}
	return out, nil
}
func (p *ProtocolEscalationProvider) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	rows, err := p.PendingForTask(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]*escalation.Escalation, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Escalation)
	}
	return out, nil
}
func (p *ProtocolEscalationProvider) CountPendingEscalations(ctx context.Context) (int, error) {
	rows, err := p.ListPendingEscalations(ctx)
	return len(rows), err
}
func (*ProtocolEscalationProvider) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	return nil, dispatcherrors.ErrAtomicResolutionUnavailable
}

var _ dispatch.RemoteSettlementProvider = (*ProtocolEscalationProvider)(nil)
