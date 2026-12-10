package mcp

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

// Positive provider doubles explicitly implement the required contract.
func (q *captureEnqueuer) ValidateRunContract(context.Context) error { return nil }

func (q *captureEnqueuer) ValidateLifecycleContract(context.Context) error { return nil }

func (q *captureEnqueuer) receiptProvider() *receiptprovider.Provider {
	q.receiptOnce.Do(func() {
		q.receipts = receiptprovider.New(receiptprovider.Hooks{Submit: func(ctx context.Context, p hostproto.EnqueueParams) error {
			var r EnqueueRequest
			if err := json.Unmarshal(p.Request, &r); err != nil {
				return err
			}
			return q.SubmitTask(ctx, r)
		}})
	})
	return q.receipts
}
func (q *captureEnqueuer) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.receiptProvider()), nil
}
func (q *captureEnqueuer) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return q.receiptProvider().SubmitGuarded(ctx, p)
}
func (q *captureEnqueuer) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return dispatch.SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: q.receiptProvider().Namespace}, nil
}
