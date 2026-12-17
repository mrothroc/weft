package runcomposition

import (
	"context"
	"github.com/google/uuid"
	"sync"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

type issuedHead struct {
	context  executor.RunStateContext
	stage    string
	visit    uint64
	identity worker.StageIdentity
}

// StageHeadResolver issues restricted effect identities, not filesystem isolation.
type StageHeadResolver struct {
	mu    sync.Mutex
	store executor.RunStateStore
	check func(context.Context) error
	heads map[string]issuedHead
}

func NewStageHeadResolver(store executor.RunStateStore, check func(context.Context) error) *StageHeadResolver {
	return &StageHeadResolver{store: store, check: check, heads: map[string]issuedHead{}}
}
func (r *StageHeadResolver) ResolveStageIdentity(ctx context.Context, c executor.RunStateContext, stage string, author executor.AffinitySession) (worker.StageIdentity, error) {
	if r.check == nil || r.store == nil {
		return worker.StageIdentity{}, &executor.SessionContinuityError{Reason: "STAGE_IDENTITY_UNAVAILABLE"}
	}
	if err := r.check(ctx); err != nil {
		return worker.StageIdentity{}, err
	}
	state, err := r.store.Load(ctx, c.Run.RunID)
	if err != nil {
		return worker.StageIdentity{}, err
	}
	if author.Principal == "" || author.SessionID == "" || c.AuthorRef != author.Principal {
		return worker.StageIdentity{}, &executor.SessionContinuityError{Reason: "STAGE_IDENTITY_UNAVAILABLE"}
	}
	id := worker.StageIdentity{Principal: uuid.NewString(), PortabilityScope: uuid.NewString()}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heads[id.Principal] = issuedHead{context: c, stage: stage, visit: uint64(len(state.StageVisits) + 1), identity: id}
	return id, nil
}
func (r *StageHeadResolver) ObserveStageInvocation(ctx context.Context, c executor.RunStateContext, stage string, visit uint64, s executor.AffinitySession) error {
	if s.SessionID == "" {
		return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	return r.checkHead(ctx, c, stage, visit, worker.StageIdentity{Principal: s.Principal, PortabilityScope: s.PortabilityScope})
}
func (r *StageHeadResolver) ObserveFreshInvocation(ctx context.Context, c executor.RunStateContext, stage string, visit uint64, head worker.StageIdentity) error {
	return r.checkHead(ctx, c, stage, visit, head)
}
func (r *StageHeadResolver) checkHead(ctx context.Context, c executor.RunStateContext, stage string, visit uint64, head worker.StageIdentity) error {
	if err := r.check(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.heads[head.Principal]
	if !ok || !h.context.Run.Equal(c.Run) || h.stage != stage || h.visit != visit || head != h.identity {
		return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
	}
	return nil
}
func (c Capabilities) BindStageIdentity(store executor.RunStateStore, check func(context.Context) error) worker.StageIdentityResolver {
	return NewStageHeadResolver(store, check)
}
