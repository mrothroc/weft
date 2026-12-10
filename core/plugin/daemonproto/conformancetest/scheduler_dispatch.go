package conformancetest

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// SchedulerDispatchCounts are independently observed durable facts, not counts
// inferred from responses. A provider adapter reads its real store.
type SchedulerDispatchCounts struct {
	Granted, Transfers, Acceptances, Feedback, QueuedRuns, ActiveSessions int
}

// SchedulerDispatchFixture binds the shared suite to real provider admission,
// terminal reporting and independent cold readers. No production hook is added.
type SchedulerDispatchFixture struct {
	Request    daemonproto.SchedulerLeaseParams
	Invoke     func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Submit     func(context.Context, daemonproto.SchedulerLeaseResult) (executor.RunAdmission, error)
	Terminal   func(context.Context, string) error
	Counts     func(context.Context) (SchedulerDispatchCounts, error)
	Restart    func(context.Context) error
	PruneQueue func(context.Context) error
}
type SchedulerDispatchFactory func(*testing.T) SchedulerDispatchFixture

// RunSchedulerDispatch verifies the producer roster against a provider's actual
// store. Both replay and maintenance must retain the accepted execution identity.
func RunSchedulerDispatch(t *testing.T, factory SchedulerDispatchFactory) {
	t.Helper()
	for _, outcome := range []string{"complete", "fail", "escalate"} {
		t.Run(outcome, func(t *testing.T) {
			f := factory(t)
			if f.Invoke == nil || f.Submit == nil || f.Terminal == nil || f.Counts == nil || f.Restart == nil || f.PruneQueue == nil {
				t.Fatal("scheduler dispatch conformance requires every native control")
			}
			initial, initialErr := f.Counts(t.Context())
			if initialErr != nil || initial != (SchedulerDispatchCounts{}) {
				t.Fatalf("fresh conformance fixture already acquired/published work: %+v %v", initial, initialErr)
			}
			call := func(method string, params any) any {
				t.Helper()
				raw, err := json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := daemonproto.DecodeSchedulerLifecycleRequest(method, raw)
				if err != nil {
					t.Fatal(err)
				}
				data, err := f.Invoke(t.Context(), method, raw)
				if err != nil {
					t.Fatal(err)
				}
				result, err := daemonproto.DecodeSchedulerLifecycleResponse(method, decoded, data)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			contract := call(daemonproto.MethodSchedulerDispatchContract, daemonproto.DispatchLifecycleContractParams{Version: 1}).(daemonproto.SchedulerDispatchContractResult)
			if contract.ProviderNamespace != f.Request.ProviderNamespace || contract.LeaseVersion != 2 {
				t.Fatal("dispatch and lease authority diverged")
			}
			lease := call(daemonproto.MethodSchedulerLease, f.Request).(daemonproto.SchedulerLeaseResult)
			if lease.Grant == nil || lease.GrantState != "ready" {
				t.Fatal("provider did not supply ready grant")
			}
			again := call(daemonproto.MethodSchedulerLease, f.Request).(daemonproto.SchedulerLeaseResult)
			if again.Grant == nil || again.Grant.Acquisition != lease.Grant.Acquisition || again.AdmissionKey != lease.AdmissionKey {
				t.Fatal("same reservation minted another acquisition")
			}
			run, err := f.Submit(t.Context(), lease)
			if err != nil {
				t.Fatal(err)
			}
			replay, err := f.Submit(t.Context(), lease)
			if err != nil || replay != run {
				t.Fatalf("accepted replay changed execution: %+v %v", replay, err)
			}
			counts, err := f.Counts(t.Context())
			want := SchedulerDispatchCounts{Granted: 1, Transfers: 1, Acceptances: 1, QueuedRuns: 1, ActiveSessions: 1}
			if err != nil || counts != want {
				t.Fatalf("admission durable accounting=%+v want=%+v error=%v", counts, want, err)
			}
			projection := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.Request.RepoRoot, RunID: run.RunID, Limit: 1}
			before := call(daemonproto.MethodSchedulerDispatchReconcile, projection).(daemonproto.SchedulerDispatchReconcileResult)
			if len(before.Observations) != 1 || !before.Observations[0].Identity.Accepted || before.Observations[0].Identity.AdmissionKey != lease.AdmissionKey || before.Observations[0].Identity.Run != run {
				t.Fatalf("accepted projection=%+v", before)
			}
			if err = f.Terminal(t.Context(), outcome); err != nil {
				t.Fatal(err)
			}
			counts, err = f.Counts(t.Context())
			want.Feedback = 1
			want.ActiveSessions = 0
			if err != nil || counts != want {
				t.Fatalf("terminal durable accounting=%+v want=%+v error=%v", counts, want, err)
			}
			if err = f.Restart(t.Context()); err != nil {
				t.Fatal(err)
			}
			cold := call(daemonproto.MethodSchedulerDispatchReconcile, projection).(daemonproto.SchedulerDispatchReconcileResult)
			if len(cold.Observations) != 1 || cold.Observations[0].Outcome != outcome || cold.Observations[0].RecoveryHold != "" || cold.Observations[0].Identity.Run != run || cold.Observations[0].Identity.ProviderAdmissionKey != before.Observations[0].Identity.ProviderAdmissionKey {
				t.Fatalf("cold terminal identity=%+v", cold)
			}
			if err = f.PruneQueue(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err = f.Restart(t.Context()); err != nil {
				t.Fatal(err)
			}
			retained := call(daemonproto.MethodSchedulerDispatchReconcile, projection).(daemonproto.SchedulerDispatchReconcileResult)
			if len(retained.Observations) != 1 || retained.Observations[0].Outcome != outcome || retained.Observations[0].Identity.Run != run || retained.Observations[0].Identity.ProviderAdmissionKey != before.Observations[0].Identity.ProviderAdmissionKey || retained.Observations[0].RecoveryHold != "" {
				t.Fatalf("queue maintenance erased retained execution: %+v", retained)
			}
			counts, err = f.Counts(t.Context())
			want.QueuedRuns = 0
			if err != nil || counts != want {
				t.Fatalf("maintenance erased ledger accounting=%+v want=%+v error=%v", counts, want, err)
			}
		})
	}
}
