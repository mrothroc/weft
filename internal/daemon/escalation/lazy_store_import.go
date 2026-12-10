package escalation

import (
	"context"
	"errors"
)

// ListAllEscalationsLimited reads pending and resolved rows without creating an
// absent database. The underlying query owns ordering and limit enforcement.
func (l *LazyStore) ListAllEscalationsLimited(ctx context.Context, limit int) ([]*Escalation, error) {
	store, err := l.ensureStore()
	if errors.Is(err, errStoreAbsent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return store.ListAllEscalationsLimited(ctx, limit)
}

// BeginImportTx is an explicit write operation and the only LazyStore operation
// allowed to create storage. It reuses the existing import transaction contract.
func (l *LazyStore) BeginImportTx(ctx context.Context) (*ImportTx, error) {
	store, err := l.ensureStoreWithCreate(true)
	if err != nil {
		return nil, err
	}
	return store.BeginImportTx(ctx)
}
