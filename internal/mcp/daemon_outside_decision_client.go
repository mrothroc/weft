package mcp

import (
	"context"
	"errors"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// ProtocolDecisionBackend is opt-in and uses the existing daemon transport.
// Constructing it advertises nothing and does not select native ownership.
type ProtocolDecisionBackend struct{ invoke DaemonInvoke }

func NewProtocolDecisionBackend(invoke DaemonInvoke) *ProtocolDecisionBackend {
	return &ProtocolDecisionBackend{invoke: invoke}
}

var _ public.OutsideDecisionBackend = (*ProtocolDecisionBackend)(nil)

func (b *ProtocolDecisionBackend) Contract(ctx context.Context, p public.OutsideDecisionContractParams) (public.OutsideDecisionContractResult, error) {
	return callDaemonContract[public.OutsideDecisionContractResult](ctx, b.invoke, public.MethodOutsideDecisionContract, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) Context(ctx context.Context, p public.OutsideDecisionContextParams) (public.OutsideDecisionContextResult, error) {
	return callDaemonContract[public.OutsideDecisionContextResult](ctx, b.invoke, public.MethodOutsideDecisionContext, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) Inventory(ctx context.Context, p public.OutsideDecisionInventoryParams) (public.OutsideDecisionInventoryResult, error) {
	return callDaemonContract[public.OutsideDecisionInventoryResult](ctx, b.invoke, public.MethodOutsideDecisionInventory, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) Publish(ctx context.Context, p public.OutsideDecisionPublishParams) (public.OutsideDecisionPublishResult, error) {
	return callDaemonContract[public.OutsideDecisionPublishResult](ctx, b.invoke, public.MethodOutsideDecisionPublish, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) PublicationRead(ctx context.Context, p public.OutsideDecisionPublicationReadParams) (public.OutsideDecisionPublicationReadResult, error) {
	return callDaemonContract[public.OutsideDecisionPublicationReadResult](ctx, b.invoke, public.MethodOutsideDecisionPublicationRead, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) SelectionAuthorize(ctx context.Context, p public.OutsideDecisionSelectionAuthorizeParams) (public.OutsideDecisionSelectionAuthorizeResult, error) {
	return callDaemonContract[public.OutsideDecisionSelectionAuthorizeResult](ctx, b.invoke, public.MethodOutsideDecisionSelectionAuthorize, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}
func (b *ProtocolDecisionBackend) SelectionRead(ctx context.Context, p public.OutsideDecisionSelectionReadParams) (public.OutsideDecisionSelectionReadResult, error) {
	return callDaemonContract[public.OutsideDecisionSelectionReadResult](ctx, b.invoke, public.MethodOutsideDecisionSelectionRead, p, public.DecodeOutsideDecisionRequest, public.DecodeOutsideDecisionResponse)
}

// ProtocolDecisionObserver is an explicit native inventory composition. Ordinary
// factories retain ProtocolEscalationProvider and its legacy observation path.
type ProtocolDecisionObserver struct {
	*ProtocolEscalationProvider
	decisions *ProtocolDecisionBackend
}

func NewProtocolDecisionObserver(invoke DaemonInvoke, root string) *ProtocolDecisionObserver {
	return &ProtocolDecisionObserver{NewProtocolEscalationProvider(invoke, root), NewProtocolDecisionBackend(invoke)}
}
func (p *ProtocolDecisionObserver) inventory(ctx context.Context, task, cursor string) (public.OutsideDecisionInventoryResult, error) {
	contract, err := p.decisions.Contract(ctx, public.OutsideDecisionContractParams{Version: 1})
	if err != nil {
		return public.OutsideDecisionInventoryResult{}, err
	}
	return p.decisions.Inventory(ctx, public.OutsideDecisionInventoryParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, RepoRoot: p.root, EntityRef: task, Filter: "pending", Cursor: cursor, Limit: 100})
}
func (p *ProtocolDecisionObserver) CountPendingEscalations(ctx context.Context) (int, error) {
	page, err := p.inventory(ctx, "", "")
	if err != nil {
		return 0, err
	}
	if page.PendingCount > uint64(^uint(0)>>1) {
		return 0, errors.New("owner pending count exceeds supported range")
	}
	return int(page.PendingCount), nil
}
func (p *ProtocolDecisionObserver) PendingForTask(ctx context.Context, task string) ([]dispatch.RemoteEscalationContext, error) {
	out := []dispatch.RemoteEscalationContext{}
	cursor, snapshot := "", ""
	seen := map[string]bool{}
	for {
		page, err := p.inventory(ctx, task, cursor)
		if err != nil {
			return nil, err
		}
		if snapshot != "" && page.SnapshotRevision != snapshot {
			return nil, errors.New("owner inventory snapshot changed")
		}
		snapshot = page.SnapshotRevision
		for _, d := range page.Items {
			out = append(out, dispatch.RemoteEscalationContext{Revision: d.Revision, Namespace: page.ProviderNamespace, Escalation: &escalation.Escalation{ID: d.ID, TaskID: d.EntityRef, Question: d.Question, Options: d.Options, Metadata: d.Metadata, CreatedAt: d.CreatedAt, ExecutorName: d.ExecutorName, ContextSummary: d.ContextSummary, WorktreePath: d.WorktreePath}})
		}
		if page.NextCursor == "" {
			return out, nil
		}
		if seen[page.NextCursor] {
			return nil, errors.New("owner inventory cursor repeated")
		}
		cursor = page.NextCursor
		seen[cursor] = true
	}
}
func (p *ProtocolDecisionObserver) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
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
