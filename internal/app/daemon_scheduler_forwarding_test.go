package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// This probe replaces only the inner provider after public composition. The
// wrapper, pinned owner check and selected local/remote dependency are real.
type schedulerForwardingProbe struct {
	mcp.TaskEnqueuer
	ctx    context.Context
	params any
	result any
	err    error
	calls  int
}

func schedulerForwarded[P, R any](p *schedulerForwardingProbe, ctx context.Context, params P) (R, error) {
	p.calls++
	p.ctx, p.params = ctx, params
	return p.result.(R), p.err
}

func (p *schedulerForwardingProbe) TransferSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchTransferParams) (daemonproto.SchedulerDispatchTransferResult, error) {
	return schedulerForwarded[daemonproto.SchedulerDispatchTransferParams, daemonproto.SchedulerDispatchTransferResult](p, ctx, params)
}

func (p *schedulerForwardingProbe) SchedulerDispatchContract(ctx context.Context) (daemonproto.SchedulerDispatchContractResult, error) {
	return schedulerForwarded[struct{}, daemonproto.SchedulerDispatchContractResult](p, ctx, struct{}{})
}

func (p *schedulerForwardingProbe) AcquireSchedulerLease(ctx context.Context, params daemonproto.SchedulerLeaseParams) (daemonproto.SchedulerLeaseResult, error) {
	return schedulerForwarded[daemonproto.SchedulerLeaseParams, daemonproto.SchedulerLeaseResult](p, ctx, params)
}

func (p *schedulerForwardingProbe) ReconcileSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	return schedulerForwarded[daemonproto.SchedulerDispatchReconcileParams, daemonproto.SchedulerDispatchReconcileResult](p, ctx, params)
}

func (p *schedulerForwardingProbe) CancelSchedulerDispatch(ctx context.Context, params daemonproto.SchedulerDispatchCancelParams) (daemonproto.SchedulerDispatchCancelResult, error) {
	return schedulerForwarded[daemonproto.SchedulerDispatchCancelParams, daemonproto.SchedulerDispatchCancelResult](p, ctx, params)
}

func (p *schedulerForwardingProbe) NackSchedulerAcquisition(ctx context.Context, params daemonproto.SchedulerNackParams) (daemonproto.SchedulerAcquisitionAckResult, error) {
	return schedulerForwarded[daemonproto.SchedulerNackParams, daemonproto.SchedulerAcquisitionAckResult](p, ctx, params)
}

func (p *schedulerForwardingProbe) ExtendSchedulerAcquisition(ctx context.Context, params daemonproto.SchedulerExtendParams) (daemonproto.SchedulerExtendResult, error) {
	return schedulerForwarded[daemonproto.SchedulerExtendParams, daemonproto.SchedulerExtendResult](p, ctx, params)
}

func TestResolveDaemonBindingsSchedulerForwarding(t *testing.T) {
	source := daemonproto.SchedulerAcquisition{AcquisitionID: "acquisition", TaskID: "task", RepoRoot: "/repo", ProviderNamespace: "owner-a", Lease: daemonproto.SchedulerLeaseRef{Token: "token", Generation: "generation"}}
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: "owner-a", RepoRoot: "/repo", WorkKey: "work", OccurrenceID: "occurrence", AdmissionKey: "admission"}
	at := time.Unix(12345, 678).UTC()
	cases := []struct {
		name           string
		params, result any
	}{
		{"TransferSchedulerDispatch", daemonproto.SchedulerDispatchTransferParams{Version: 1, Source: source, Origin: origin, EffectID: "transfer", CommandDigest: "transfer-digest"}, daemonproto.SchedulerDispatchTransferResult{Version: 1, Receipt: daemonproto.SchedulerDispatchTransferReceipt{Version: 1, Source: source, Origin: origin, EffectID: "transfer", CommandDigest: "transfer-digest", AcknowledgedAt: at}}},
		{"SchedulerDispatchContract", nil, daemonproto.SchedulerDispatchContractResult{Version: 1, Contract: daemonproto.SchedulerDispatchContract, ProviderNamespace: "owner-a", LeaseVersion: 2, Methods: daemonproto.SchedulerDispatchMethods(), NegativeSeal: "durable-fenced-v1"}},
		{"AcquireSchedulerLease", daemonproto.SchedulerLeaseParams{Version: 2, Action: "resolve", ReservationID: "reservation", ProviderNamespace: "owner-a", RepoRoot: "/repo", ProducerID: "producer", RequestDigest: "request"}, daemonproto.SchedulerLeaseResult{Version: 2, ReservationID: "reservation", ProviderNamespace: "owner-a", ReceiptID: "sealed", State: "sealed_no_grant", AcknowledgedAt: at}},
		{"ReconcileSchedulerDispatch", daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: "owner-a", RepoRoot: "/repo", Cursor: "input", Limit: 17, RunID: "run"}, daemonproto.SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: "owner-a", RepoRoot: "/repo", Cursor: "output", Complete: true, NextDue: &at, Observations: []daemonproto.SchedulerDispatchObservation{{Identity: daemonproto.SchedulerDispatchExecutionIdentity{Version: 1, AdmissionKey: "accepted-key", OccurrenceID: "occurrence"}}}}},
		{"CancelSchedulerDispatch", daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: origin, Source: &source, EffectID: "cancel", CommandDigest: "cancel-digest"}, daemonproto.SchedulerDispatchCancelResult{Version: 1, Origin: origin, EffectID: "cancel", CommandDigest: "cancel-digest", Result: "cancelled", AcknowledgedAt: at}},
		{"NackSchedulerAcquisition", daemonproto.SchedulerNackParams{Version: 1, Acquisition: source, Reason: "unsent"}, daemonproto.SchedulerAcquisitionAckResult{Version: 1, Acquisition: source, Operation: "nack", Result: "released"}},
		{"ExtendSchedulerAcquisition", daemonproto.SchedulerExtendParams{Version: 1, Acquisition: source, By: 13 * time.Second}, daemonproto.SchedulerExtendResult{Version: 1, Acquisition: source, ExpiresAt: at}},
	}
	for _, remote := range []bool{false, true} {
		name := "local"
		if remote {
			name = "remote"
		}
		t.Run(name, func(t *testing.T) {
			for _, control := range []string{"success", "owner_latch", "absent_inner_port", "inner_typed_refusal", "owner_latch_absent"} {
				t.Run(control, func(t *testing.T) {
					root := characterizationAppIsolation(t)
					t.Setenv("USERPROFILE", t.TempDir())
					t.Setenv("XDG_CACHE_HOME", t.TempDir())
					pm, router, old := bindingFixture(t, root, remote)
					b := resolveBindingFixture(t, root, router)
					q := b.Deps.LocalEnqueuer
					if remote {
						q = b.Deps.Enqueuer
					}
					wrapper, ok := q.(*guardedDaemonEnqueuer)
					if !ok {
						t.Fatalf("composition lost guard: %T", q)
					}
					if _, ok := wrapper.enqueuer.(dispatch.SchedulerDispatchTransferer); !ok {
						t.Fatalf("underlying transfer port missing: %T", wrapper.enqueuer)
					}
					if _, ok := wrapper.enqueuer.(dispatch.SchedulerBackend); !ok {
						t.Fatalf("underlying scheduler backend missing: %T", wrapper.enqueuer)
					}
					probe := &schedulerForwardingProbe{}
					wrapper.enqueuer = probe
					if control == "absent_inner_port" || control == "owner_latch_absent" {
						wrapper.enqueuer = struct{ mcp.TaskEnqueuer }{}
					}
					if control == "owner_latch" || control == "owner_latch_absent" {
						characterizationInsertAppPlugin(pm, old.tag, plugin.SourceBundled, &characterizationAppTransport{tag: old.tag}, "daemon")
						if err := b.Router.ValidateBindings("scheduler regression"); !plugin.IsDaemonRestartRequired(err) {
							t.Fatalf("owner replacement did not latch: %v", err)
						}
					}
					for _, tc := range cases {
						t.Run(tc.name, func(t *testing.T) {
							method := reflect.ValueOf(q).MethodByName(tc.name)
							if !method.IsValid() {
								t.Fatalf("ResolveDaemonBindings erased %s", tc.name)
							}
							probe.calls = 0
							probe.result = tc.result
							probe.err = nil
							if control == "inner_typed_refusal" {
								probe.err = daemonproto.ErrorWithKind("CONFLICT", "successor replaced occurrence", daemonproto.ErrorKindLifecycleConflict)
							}
							type contextKey struct{}
							ctx := context.WithValue(t.Context(), contextKey{}, tc.name)
							args := []reflect.Value{reflect.ValueOf(ctx)}
							if tc.params != nil {
								args = append(args, reflect.ValueOf(tc.params))
							}
							out := method.Call(args)
							var err error
							if !out[1].IsNil() {
								err = out[1].Interface().(error)
							}
							switch control {
							case "owner_latch", "owner_latch_absent":
								if !plugin.IsDaemonRestartRequired(err) || probe.calls != 0 {
									t.Fatalf("latch crossed: err=%v calls=%d", err, probe.calls)
								}
							case "absent_inner_port":
								var unavailable *dispatch.ProviderLifecycleUnavailableError
								if !errors.As(err, &unavailable) || unavailable.Provider != wrapper.ProviderName() || unavailable.Missing == "" || probe.calls != 0 {
									t.Fatalf("missing typed unavailable: err=%v calls=%d", err, probe.calls)
								}
							default:
								wantParams := tc.params
								if wantParams == nil {
									wantParams = struct{}{}
								}
								if probe.calls != 1 || probe.ctx != ctx || !reflect.DeepEqual(probe.params, wantParams) {
									t.Fatalf("forward changed request/context: calls=%d params=%#v want=%#v", probe.calls, probe.params, wantParams)
								}
								if !reflect.DeepEqual(out[0].Interface(), tc.result) || err != probe.err {
									t.Fatalf("forward changed result/refusal: got=%#v err=%v want=%#v err=%v", out[0].Interface(), err, tc.result, probe.err)
								}
							}
							if control == "owner_latch" || control == "owner_latch_absent" || control == "absent_inner_port" {
								if !out[0].IsZero() {
									t.Fatalf("refused call returned provider result: %#v", out[0].Interface())
								}
							}
						})
					}
				})
			}
		})
	}
}
