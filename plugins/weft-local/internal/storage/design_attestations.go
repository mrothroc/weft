package storage

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Optional ports require a real local transaction; remote callback-based
// implementations of Store.WithTx must not advertise this capability.
type DesignAttestationTransactionStore interface {
	WithDesignAttestationTx(ctx context.Context, fn func(Store) error) error
}

type DesignAttestationReader interface {
	GetDesignAttestation(ctx context.Context, attestationID string) (*model.DesignAttestation, error)
	GetLatestDesignAttestation(ctx context.Context, designID string) (*model.DesignAttestation, error)
	ListDesignAttestations(ctx context.Context, filter DesignAttestationFilter) ([]model.DesignAttestation, error)
}

// Only a transaction handle implements the writer. Sequence and CreatedAt are
// assigned by storage; all reviewed/applied revision fields are caller-supplied.
type DesignAttestationWriter interface {
	CreateDesignAttestation(ctx context.Context, attestation model.DesignAttestation) (*model.DesignAttestation, error)
}

type DesignAttestationFilter struct {
	TaskID   string
	DesignID string
	Limit    int
	Offset   int
}

type DesignApprovalGrandfatherReader interface {
	GetDesignApprovalGrandfather(ctx context.Context, taskID string) (*model.DesignApprovalGrandfather, error)
	GetDesignApprovalCutover(ctx context.Context) (*model.DesignApprovalCutover, error)
}

type DesignAttestationContextReader interface {
	GetDesignCycleState(ctx context.Context, taskID string) (*model.DesignCycleState, error)
	GetLatestStructuralDesignReview(ctx context.Context, designID string, revision model.DesignRevision) (*model.ReviewResult, error)
}
