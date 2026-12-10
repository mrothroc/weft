package dispatch_test

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/testutil/receiptprovider/adapter/observations"
)

// Positive provider doubles explicitly implement the required contract.
func (q *acceptanceBeforeError) ValidateRunContract(context.Context) error { return nil }
func (q *collaborators) ValidateRunContract(context.Context) error         { return nil }

func (q *acceptanceBeforeError) ValidateLifecycleContract(context.Context) error { return nil }
func (q *collaborators) ValidateLifecycleContract(context.Context) error         { return nil }

func (*safetyQueue) ValidateLifecycleContract(context.Context) error { return nil }

// The shared double owns receipt state; existing collaborators retain only
// effect hooks, so fixture traces cannot count receipt reads as enqueue effects.
type receiptEffects interface {
	dispatch.TaskEnqueuer
	dispatch.WorkSessionBeginner
	dispatch.DispatchLifecycle
}

func (q *collaborators) receiptProvider() *receiptprovider.Provider { return q.receiptProviderFor(q) }
func (q *collaborators) receiptProviderFor(owner receiptEffects) *receiptprovider.Provider {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.receipts == nil {
		hooks := receiptprovider.Hooks{Submit: observations.Submit(owner.SubmitTask, observations.SubmitOptions[dispatch.EnqueueRequest]{})}
		hooks = observations.WithSessions(hooks, owner.BeginWorkSession, owner.EndWorkSession, observations.SessionOptions{Abandon: true, OmitReleaseID: true})
		hooks = observations.WithLifecycle(hooks, owner)
		q.receipts = receiptprovider.New(hooks)
	}
	return q.receipts
}
func (q *collaborators) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProvider()), nil
}
func (q *collaborators) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return q.receiptProvider().SubmitGuarded(ctx, p)
}
func (q *collaborators) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return dispatch.SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: q.receiptProvider().Namespace}, nil
}

func (q *enqueueAcceptanceProbe) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}
func (q *redispatchProbe) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}
func (q *safetyQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}
func (q *safetyQueue) BeginWorkSession(ctx context.Context, b dispatch.WorkSessionBegin) (*dispatch.WorkSessionRecord, error) {
	return q.sessions.BeginWorkSession(ctx, b)
}
func (q *safetyQueue) EndWorkSession(ctx context.Context, id, status string) error {
	return q.sessions.EndWorkSession(ctx, id, status)
}
func (q *safetyQueue) ReopenForRedispatch(ctx context.Context, id, reason, actor string) error {
	return q.lifecycle.ReopenForRedispatch(ctx, id, reason, actor)
}
func (q *safetyQueue) RestoreEscalated(ctx context.Context, id, reason string) error {
	return q.lifecycle.RestoreEscalated(ctx, id, reason)
}

func (q *journalBarrierQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}

// receiptScenario forwards real journal intents, provider effects and reads;
// its only state is the captured current epoch, never a second receipt ledger.
type receiptScenario struct {
	store   *admissionstore.Store
	record  admissionstore.Record
	backend daemonproto.DispatchLifecycleBackend
	epoch   daemonproto.DispatchLifecycleReadParams
}

func openReceiptScenario(ctx context.Context, store *admissionstore.Store, r admissionstore.Record, q dispatch.GuardedProvider) (*receiptScenario, error) {
	backend, err := q.LifecycleBackend(ctx)
	if err != nil {
		return nil, err
	}
	intent, err := store.BeginProviderEpoch(ctx, r)
	if err != nil {
		return nil, err
	}
	opened, err := backend.Open(ctx, intent)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(opened)
	if err != nil {
		return nil, err
	}
	epoch, err := store.RecordProviderHandle(ctx, r, intent, raw)
	if err != nil {
		return nil, err
	}
	return &receiptScenario{store, r, backend, epoch}, nil
}
func (f *receiptScenario) read(ctx context.Context) error {
	result, err := f.backend.Read(ctx, f.epoch)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = f.store.SettleProviderSnapshot(ctx, f.record, f.epoch, raw)
	return err
}
func (f *receiptScenario) apply(ctx context.Context, command daemonproto.DispatchLifecycleCommand, acknowledge bool) (admissionstore.Effect, error) {
	params, err := f.store.GrantProviderEffect(ctx, f.record, f.epoch, command)
	if err != nil {
		return admissionstore.Effect{}, err
	}
	effect := admissionstore.Effect{ID: params.EffectID, Digest: params.CommandDigest}
	if _, err = f.backend.Apply(ctx, params); err != nil {
		return effect, err
	}
	if acknowledge {
		err = f.read(ctx)
	}
	return effect, err
}

// grantFixtureEffect leaves a real fenced intent unapplied for absence recovery.
func grantFixtureEffect(ctx context.Context, store *admissionstore.Store, r admissionstore.Record, q *safetyQueue, command daemonproto.DispatchLifecycleCommand) (admissionstore.Effect, bool, error) {
	f, err := openReceiptScenario(ctx, store, r, q)
	if err != nil {
		return admissionstore.Effect{}, false, err
	}
	effect, err := store.GrantProviderEffect(ctx, r, f.epoch, command)
	return admissionstore.Effect{ID: effect.EffectID, Digest: effect.CommandDigest}, err == nil, err
}

func (q *acceptanceBeforeError) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProviderFor(q)), nil
}

type poolExecutionTaskCreator struct{ *collaborators }

func (c poolExecutionTaskCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	return "task", c.effect("create")
}
