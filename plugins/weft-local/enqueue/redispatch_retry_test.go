package enqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

type retryLifecycle struct {
	hostMockHydrator
	status            string
	restores, reopens int
	now               time.Time
}

func (p *retryLifecycle) Get(context.Context, string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: "task", Status: p.status}, nil
}
func (*retryLifecycle) EscalatedState() string { return "paused" }
func (*retryLifecycle) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "simple-pipeline", nil
}
func (p *retryLifecycle) ReopenForRedispatch(context.Context, string, string, string) error {
	p.status = "working"
	p.reopens++
	return nil
}
func (p *retryLifecycle) RestoreEscalated(context.Context, string, string) error {
	p.status = "paused"
	p.restores++
	return nil
}
func (*retryLifecycle) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return []*escalation.Escalation{{ID: "pause", TaskID: "task", ExecutorName: "engine"}}, nil
}
func (*retryLifecycle) ResolveEscalation(context.Context, string, string, string) (*escalation.Escalation, error) {
	return nil, nil
}
func (*retryLifecycle) ProviderName() string { return "local" }
func (p *retryLifecycle) LastConsumerPulse(context.Context, string) (hostproto.WorkerLivenessResult, error) {
	return hostproto.WorkerLivenessResult{Found: true, LastSeen: &p.now}, nil
}

func TestRedispatchAcceptedAckLostRetryOneQueueRow(t *testing.T) {
	f := newReceiptHostFixture(t, true)
	store := f.store
	calls, acceptedReads := 0, 0
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		result, err := f.invoke(ctx, method, raw)
		if method == hostproto.MethodEnqueue && err == nil {
			calls++
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
		}
		if method == daemonproto.MethodDispatchLifecycleRead && err == nil {
			out, e := daemonproto.DecodeDispatchLifecycleReadResult(result)
			if e != nil {
				return nil, e
			}
			if out.Phase == "accepted" {
				acceptedReads++
			}
		}
		return result, err
	}
	deps := f.deps
	deps.Enqueuer = mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })

	var first dispatch.RedispatchOutcome
	for i := 0; i < 2; i++ {
		p, err := dispatch.NewService(deps).PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.taskID, Model: "model"}, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatal(err)
		}
		out, err := p.Submit(t.Context())
		p.FinalizeSession(t.Context())
		if i == 0 {
			first = out
			if err == nil || out.Status != "submission_unknown" {
				t.Fatalf("first=%+v error=%v", out, err)
			}
		} else if err != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted || calls != 1 || acceptedReads != 1 || out.RunID != first.RunID || out.AdmissionKey != first.AdmissionKey {
			// Exact reconciliation state machine: a retained acceptance receipt settles retry without a second enqueue.
			t.Fatalf("retry=%+v error=%v first=%+v", out, err, first)
		}
	}
	var count int
	if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || f.effects("reopen") != 1 || f.effects("restore") != 0 {
		t.Fatalf("rows=%d reopen=%d restore=%d", count, f.effects("reopen"), f.effects("restore"))
	}
}
func TestLocalDaemonEnqueueInfrastructureErrorIsNotInvalidParams(t *testing.T) {
	store := newTestDB(t)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	envelope, _ := guardedProviderFixture(t, plugin, store)
	if _, err = store.DB().ExecContext(t.Context(), "DROP TABLE task_queue"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	_, err = plugin.HandleComponentRequest(t.Context(), "daemon", "enqueue", raw)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INTERNAL" {
		t.Fatalf("infrastructure failure=%v want INTERNAL", err)
	}
}

func TestLocalDaemonEnqueueConflictPreservesWireCode(t *testing.T) {
	store := newTestDB(t)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	envelope, request := guardedProviderFixture(t, plugin, store)
	submit := func() error {
		var err error
		envelope.Request, err = json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		envelope.RequestDigest, err = daemonproto.DispatchRequestDigest(envelope.Request)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		_, err = plugin.HandleComponentRequest(t.Context(), "daemon", "enqueue", raw)
		return err
	}
	if err := submit(); err != nil {
		t.Fatalf("first admission: %v", err)
	}
	request.Contract.RevisionBudget++
	err = submit()
	var protocol *transport.ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != transport.ProtocolCodeConflict {
		t.Fatalf("different digest error=%v want CONFLICT", err)
	}
	var count int
	if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("queue rows=%d want original accepted admission only", count)
	}
}

func TestExpectedDedupNamespaceFencesProviderTransaction(t *testing.T) {
	store := newTestDB(t)
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	envelope, _ := guardedProviderFixture(t, plugin, store)
	envelope.ExpectedDedupNamespaceID = "another-store"
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	_, err = plugin.HandleComponentRequest(t.Context(), "daemon", "enqueue", raw)
	var count int
	if qerr := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&count); qerr != nil {
		t.Fatal(qerr)
	}
	if err == nil || count != 0 {
		t.Fatalf("wrong namespace accepted: rows=%d err=%v", count, err)
	}
}
