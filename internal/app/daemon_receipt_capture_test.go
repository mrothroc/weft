package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func journalSeedTask(t *testing.T, store *journalProviderStore, id string) {
	t.Helper()
	now := timefmt.Format(time.Now())
	if _, err := store.DB().Exec("INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES(?,'journal-project','fixture task',?,?)", id, now, now); err != nil {
		t.Fatal(err)
	}
}
func newReceiptCaptureEnqueuer(t *testing.T, root string, names ...string) *appCaptureEnqueuer {
	t.Helper()
	provider, store := journalAppProvider(t, root)
	journalSeedTask(t, store, "task-e2e-1")
	journalSeedTask(t, store, "task-e2e-2")
	q := new(appCaptureEnqueuer)
	if len(names) == 0 {
		names = []string{"claude"}
	}
	q.receipts = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == hostproto.MethodEnqueue {
			p, err := hostproto.DecodeGuardedEnqueueParams(raw)
			if err != nil {
				return nil, err
			}
			if err = json.Unmarshal(p.Request, &q.lastReq); err != nil {
				return nil, err
			}
		}
		return provider.HandleComponentRequest(ctx, "daemon", method, raw)
	}, func() []string { return names })
	return q
}
func (q *appCaptureEnqueuer) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.receipts.LifecycleBackend(ctx)
}
func (q *appCaptureEnqueuer) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return q.receipts.SubmissionDedupContract(ctx)
}
func (q *appCaptureEnqueuer) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return q.receipts.SubmitGuarded(ctx, p)
}
