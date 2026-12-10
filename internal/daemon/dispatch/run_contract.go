package dispatch

import (
	"context"
	"fmt"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// RunContractProvider refuses preparation unless the provider supports admission and grant identity.
type RunContractProvider interface{ ValidateRunContract(context.Context) error }

func requireRunContract(ctx context.Context, enqueuer TaskEnqueuer) error {
	p, ok := enqueuer.(RunContractProvider)
	if !ok {
		return fmt.Errorf("dispatch requires provider run_contract v1")
	}
	if err := p.ValidateRunContract(ctx); err != nil {
		return err
	}
	return requireLifecycleContract(ctx, enqueuer)
}

// ValidateRunContract explicitly opts the local adapter into the identity contract.
func (e *LocalEnqueuer) ValidateRunContract(ctx context.Context) error {
	if e == nil || e.backend == nil {
		return fmt.Errorf("local queue backend unavailable")
	}
	p, ok := e.backend.(RunContractProvider)
	if !ok {
		return fmt.Errorf("local queue backend requires run_contract v1")
	}
	return p.ValidateRunContract(ctx)
}

// SubmissionDedupAttestation identifies both the guarantee and its durable ledger.
var ErrSubmissionDedupUnavailable = admissionstore.ErrDedupRequired

type SubmissionDedupAttestation struct{ Contract, NamespaceID string }
type SubmissionDedupProvider interface {
	SubmissionDedupContract(context.Context) (SubmissionDedupAttestation, error)
}

func (e *LocalEnqueuer) SubmissionDedupContract(ctx context.Context) (SubmissionDedupAttestation, error) {
	if e == nil || e.backend == nil {
		return SubmissionDedupAttestation{}, fmt.Errorf("dedup backend unavailable")
	}
	p, ok := e.backend.(SubmissionDedupProvider)
	if !ok {
		return SubmissionDedupAttestation{}, ErrSubmissionDedupUnavailable
	}
	return p.SubmissionDedupContract(ctx)
}
