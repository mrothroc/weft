package weftlocal

import (
	"context"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

var _ storage.DesignAttestationTransactionStore = (*lazyStore)(nil)
var _ storage.DesignAttestationReader = (*lazyStore)(nil)
var _ storage.DesignApprovalGrandfatherReader = (*lazyStore)(nil)
var _ storage.DesignAttestationContextReader = (*lazyStore)(nil)

// The optional attestation ports join the same lazy opener; they never replace
// a real SQLite transaction with remote callback-based writes.
func (l *lazyStore) WithDesignAttestationTx(ctx context.Context, fn func(storage.Store) error) error {
	store, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	port, ok := store.(storage.DesignAttestationTransactionStore)
	if !ok {
		return fmt.Errorf("attestation_storage_required: %w", model.ErrServiceUnavailable)
	}
	return port.WithDesignAttestationTx(ctx, fn)
}
func lazyAttestationReadPort[T any](ctx context.Context, l *lazyStore) (T, error) {
	var zero T
	store, err := l.resolveRead(ctx)
	if err != nil {
		return zero, err
	}
	port, ok := store.(T)
	if !ok {
		return zero, fmt.Errorf("attestation reader unavailable: %w", model.ErrServiceUnavailable)
	}
	return port, nil
}
func (l *lazyStore) GetDesignAttestation(ctx context.Context, id string) (*model.DesignAttestation, error) {
	p, err := lazyAttestationReadPort[storage.DesignAttestationReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetDesignAttestation(ctx, id)
}
func (l *lazyStore) GetLatestDesignAttestation(ctx context.Context, id string) (*model.DesignAttestation, error) {
	p, err := lazyAttestationReadPort[storage.DesignAttestationReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetLatestDesignAttestation(ctx, id)
}
func (l *lazyStore) ListDesignAttestations(ctx context.Context, f storage.DesignAttestationFilter) ([]model.DesignAttestation, error) {
	p, err := lazyAttestationReadPort[storage.DesignAttestationReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.ListDesignAttestations(ctx, f)
}
func (l *lazyStore) GetDesignApprovalGrandfather(ctx context.Context, id string) (*model.DesignApprovalGrandfather, error) {
	p, err := lazyAttestationReadPort[storage.DesignApprovalGrandfatherReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetDesignApprovalGrandfather(ctx, id)
}
func (l *lazyStore) GetDesignApprovalCutover(ctx context.Context) (*model.DesignApprovalCutover, error) {
	p, err := lazyAttestationReadPort[storage.DesignApprovalGrandfatherReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetDesignApprovalCutover(ctx)
}
func (l *lazyStore) GetDesignCycleState(ctx context.Context, id string) (*model.DesignCycleState, error) {
	p, err := lazyAttestationReadPort[storage.DesignAttestationContextReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetDesignCycleState(ctx, id)
}
func (l *lazyStore) GetLatestStructuralDesignReview(ctx context.Context, id string, r model.DesignRevision) (*model.ReviewResult, error) {
	p, err := lazyAttestationReadPort[storage.DesignAttestationContextReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return p.GetLatestStructuralDesignReview(ctx, id, r)
}

func (l *lazyStore) GetDesignOperatorOverride(ctx context.Context, id, applied string) (*model.DesignOperatorOverride, error) {
	reader, err := lazyAttestationReadPort[storage.DesignOperatorOverrideReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return reader.GetDesignOperatorOverride(ctx, id, applied)
}

func (l *lazyStore) GetTaskDesignCompletion(ctx context.Context, id string) (*taskaudit.DesignApproval, error) {
	reader, err := lazyAttestationReadPort[storage.TaskDesignCompletionReader](ctx, l)
	if err != nil {
		return nil, err
	}
	return reader.GetTaskDesignCompletion(ctx, id)
}
