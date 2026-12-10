package dispatch

import (
	"context"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	"wefthq.dev/weft/internal/testutil/receiptprovider/adapter/observations"
)

// Positive provider doubles explicitly implement the required contract.
func (q *admissionQueue) ValidateRunContract(context.Context) error { return nil }

func (q *admissionQueue) ValidateLifecycleContract(context.Context) error { return nil }

func (*retirementMismatchQueue) ValidateLifecycleContract(context.Context) error { return nil }

func (q *admissionQueue) receiptProvider() *receiptprovider.Provider {
	return q.receiptProviderFor(q.SubmitTask)
}
func (q *admissionQueue) receiptProviderFor(submit func(context.Context, EnqueueRequest) error) *receiptprovider.Provider {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.receipts == nil {
		hooks := receiptprovider.Hooks{Submit: observations.Submit(submit, observations.SubmitOptions[EnqueueRequest]{})}
		if q.sessions != nil {
			hooks = observations.WithSessions(hooks, q.sessions.BeginWorkSession, q.sessions.EndWorkSession, observations.SessionOptions{})
		}
		q.receipts = receiptprovider.New(hooks)
	}
	return q.receipts
}
func (q *admissionQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return NewCheckedLifecycleBackend(q.receiptProvider()), nil
}
func (q *admissionQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return q.receiptProvider().SubmitGuarded(ctx, p)
}
func (q *admissionQueue) SubmissionDedupContract(context.Context) (SubmissionDedupAttestation, error) {
	return SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: q.receiptProvider().Namespace}, nil
}

func (q *retirementMismatchQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return NewCheckedLifecycleBackend(q.receiptProviderFor(q.SubmitTask)), nil
}
func (q *lifecycleGateQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	if err := q.ValidateLifecycleContract(context.Background()); err != nil {
		return nil, NewProviderLifecycleUnavailable("fixture", "contract", err)
	}
	return q.admissionQueue.LifecycleBackend(context.Background())
}
