package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_ConformanceAccounting(t *testing.T) {
	conformancetest.RunSchedulerDispatch(t, schedulerDispatchConformanceFixture)
}
func schedulerDispatchConformanceFixture(t *testing.T) conformancetest.SchedulerDispatchFixture {
	t.Helper()
	var original json.RawMessage
	f, deps, request := schedulerUnleasedServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method == hostproto.MethodEnqueue {
			original = append(json.RawMessage(nil), raw...)
		}
		return next(ctx, method, raw)
	})
	current := f
	registry := schedulerProjectionRegistry(t, f)
	var admitted executor.RunAdmission
	return conformancetest.SchedulerDispatchFixture{
		Request: request,
		Invoke: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			result, err := registry.HandleRequest(ctx, "dispatch-conformance", "daemon", method, raw)
			return result, schedulerResponseEvidence(err)
		},
		Submit: func(ctx context.Context, lease daemonproto.SchedulerLeaseResult) (executor.RunAdmission, error) {
			if len(original) > 0 {
				result, err := current.store.SubmitDispatch(ctx, original)
				return result.RunAdmission, err
			}
			prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(ctx, dispatch.EnqueueInput{Executor: "engine"}, lease, dispatch.ConfigSnapshot{})
			if err != nil {
				return executor.RunAdmission{}, err
			}
			defer prepared.FinalizeSession(ctx)
			outcome, err := prepared.Submit(ctx)
			if err != nil {
				return executor.RunAdmission{}, err
			}
			var p hostproto.EnqueueParams
			if err = json.Unmarshal(original, &p); err != nil {
				return executor.RunAdmission{}, err
			}
			var request dispatch.EnqueueRequest
			if err = json.Unmarshal(p.Request, &request); err != nil {
				return executor.RunAdmission{}, err
			}
			if request.Run.RunID != outcome.RunID {
				return executor.RunAdmission{}, fmt.Errorf("published run diverged")
			}
			admitted = request.Run
			return admitted, nil
		},
		Terminal: func(ctx context.Context, kind string) error {
			backend, lease := schedulerHostWorker(t, current)
			binding := daemonproto.WorkerExecutionBinding{Run: &lease.Run, ExecutionID: lease.ExecutionID, Lease: &executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}}
			var params any
			method := backend.handleComplete
			switch kind {
			case "complete":
				enterSchedulerWorkerCheckedWork(t, backend, lease)
				params = daemonproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}
			case "fail":
				method = backend.handleFail
				params = daemonproto.WorkerFailParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Reason: "conformance failure"}
			case "escalate":
				method = backend.handleEscalate
				params = daemonproto.WorkerEscalateParams{WorkerExecutionBinding: binding, LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{TaskID: lease.TaskID, Reason: "conformance policy", Question: "operator decision"}}
			default:
				return fmt.Errorf("unsupported conformance outcome %q", kind)
			}
			raw, err := json.Marshal(params)
			if err != nil {
				return err
			}
			_, err = method(ctx, raw)
			return err
		},
		Counts: func(ctx context.Context) (out conformancetest.SchedulerDispatchCounts, err error) {
			queries := []struct {
				sql    string
				target *int
			}{
				{"SELECT count(*) FROM dispatch_session_reservations WHERE reservation_kind='scheduler_lease' AND state='granted'", &out.Granted},
				{"SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND effect_kind='scheduler_transfer'", &out.Transfers},
				{"SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND effect_kind='acceptance'", &out.Acceptances},
				{"SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND effect_kind='scheduler_feedback'", &out.Feedback},
				{"SELECT count(*) FROM task_queue", &out.QueuedRuns},
				{"SELECT count(*) FROM work_sessions WHERE status='active'", &out.ActiveSessions},
			}
			for _, query := range queries {
				if err = current.store.DB().QueryRowContext(ctx, query.sql).Scan(query.target); err != nil {
					return out, err
				}
			}
			return out, nil
		},
		Restart: func(context.Context) error {
			current = producerSecondConnection(t, current)
			registry = schedulerProjectionRegistry(t, current)
			return nil
		},
		PruneQueue: func(ctx context.Context) error {
			result, err := current.store.DB().ExecContext(ctx, "DELETE FROM task_queue WHERE run_id=? AND status IN ('completed','failed')", admitted.RunID)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("maintenance removed %d queue rows", n)
			}
			return nil
		},
	}
}
