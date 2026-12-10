package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

type producerQueue struct{ *receiptprovider.Provider }

func (q producerQueue) SubmitTask(context.Context, dispatch.EnqueueRequest) error {
	return errors.New("unexpected unguarded submission")
}
func (q producerQueue) ValidateRunContract(context.Context) error       { return nil }
func (q producerQueue) ValidateLifecycleContract(context.Context) error { return nil }
func (q producerQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return dispatch.NewCheckedLifecycleBackend(q.Provider), nil
}
func (q producerQueue) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return dispatch.SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: q.Namespace}, nil
}
func (q producerQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	return q.Provider.SubmitGuarded(ctx, p)
}

type producerScope struct {
	ids    []string
	events *[]string
}

func (s *producerScope) Recompute(context.Context) error {
	*s.events = append(*s.events, "scope")
	return nil
}
func (s *producerScope) CurrentScope() []string { return s.ids }
func (s *producerScope) OnItemComplete(context.Context, string, string) (bool, error) {
	return false, errors.New("unexpected local completion")
}

type producerProvider struct {
	t           *testing.T
	ns, root    string
	journal     *admissionstore.Store
	events      []string
	contractErr error
	acquireErr  error
}

func (p *producerProvider) SchedulerDispatchContract(context.Context) (daemonproto.SchedulerDispatchContractResult, error) {
	p.events = append(p.events, "contract")
	return daemonproto.SchedulerDispatchContractResult{Version: 1, Contract: daemonproto.SchedulerDispatchContract, ProviderNamespace: p.ns, LeaseVersion: 2, Methods: daemonproto.SchedulerDispatchMethods(), NegativeSeal: "durable-fenced-v1", Transfer: "atomic-selection-submission-v1", Feedback: "atomic-worker-outcome-v1", Cancellation: "exact-occurrence-v1", Retention: "authority-lifetime"}, p.contractErr
}
func (p *producerProvider) AcquireSchedulerLease(ctx context.Context, r daemonproto.SchedulerLeaseParams) (daemonproto.SchedulerLeaseResult, error) {
	p.events = append(p.events, r.Action)
	if n, err := p.journal.CountSchedulerCapacity(ctx, p.root); err != nil || n != 1 {
		p.t.Errorf("Lease sent without durable N=1 reservation: %d %v", n, err)
	}
	if r.Action == "acquire" && p.acquireErr != nil {
		return daemonproto.SchedulerLeaseResult{}, p.acquireErr
	}
	return daemonproto.SchedulerLeaseResult{Version: 2, ReservationID: r.ReservationID, ProviderNamespace: r.ProviderNamespace, RepoRoot: r.RepoRoot, ProducerID: r.ProducerID, RequestDigest: r.RequestDigest, State: "sealed_no_grant", Reason: "resolved_before_grant", ReceiptID: "negative-" + r.ReservationID, AcknowledgedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, nil
}
func (p *producerProvider) ReconcileSchedulerDispatch(_ context.Context, r daemonproto.SchedulerDispatchReconcileParams) (daemonproto.SchedulerDispatchReconcileResult, error) {
	p.events = append(p.events, "reconcile")
	return daemonproto.SchedulerDispatchReconcileResult{Version: 1, ProviderNamespace: r.ProviderNamespace, RepoRoot: r.RepoRoot, Observations: []daemonproto.SchedulerDispatchObservation{}, Complete: true}, nil
}
func (p *producerProvider) CancelSchedulerDispatch(context.Context, daemonproto.SchedulerDispatchCancelParams) (daemonproto.SchedulerDispatchCancelResult, error) {
	return daemonproto.SchedulerDispatchCancelResult{}, errors.New("unexpected cancel")
}
func (p *producerProvider) NackSchedulerAcquisition(context.Context, daemonproto.SchedulerNackParams) (daemonproto.SchedulerAcquisitionAckResult, error) {
	return daemonproto.SchedulerAcquisitionAckResult{}, errors.New("unexpected Nack")
}
func (p *producerProvider) ExtendSchedulerAcquisition(context.Context, daemonproto.SchedulerExtendParams) (daemonproto.SchedulerExtendResult, error) {
	return daemonproto.SchedulerExtendResult{}, errors.New("unexpected Extend")
}

func producerFixture(t *testing.T) (*daemon.Producer, *producerProvider, *producerScope) {
	t.Helper()
	producerPrivateHome(t)
	root := t.TempDir()
	q := producerQueue{receiptprovider.New(receiptprovider.Hooks{})}
	journal := admissionstore.New(filepath.Join(root, "daemon.db"))
	backend := &producerProvider{t: t, ns: q.Namespace, root: root, journal: journal}
	scope := &producerScope{events: &backend.events, ids: []string{"scope-a"}}
	service := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.Active(t), ProjectRoot: root, Enqueuer: q, AdmissionJournal: journal})
	producer, err := daemon.NewProducer(daemon.Config{MaxConcurrent: 1, DispatchInterval: time.Second}, daemon.ProducerDeps{Service: service, Backend: backend, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	return producer, backend, scope
}

func TestSchedulerProducer_NegotiationBeforeReservation(t *testing.T) {
	p, b, _ := producerFixture(t)
	b.contractErr = errors.New("v1 provider")
	err := p.Pass(t.Context())
	var refusal *dispatch.ProviderLifecycleUnavailableError
	if !errors.As(err, &refusal) || refusal.Missing != "scheduler_lease v2 acquire/resolve" {
		t.Fatalf("missing typed v2 refusal: %v", err)
	}
	if _, err = os.Stat(filepath.Join(b.root, "daemon.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("negotiation refusal touched journal: %v", err)
	}
	if len(b.events) != 1 || b.events[0] != "contract" {
		t.Fatalf("effect before negotiation: %v", b.events)
	}
}
func TestSchedulerProducer_NegativeQuotaReusable(t *testing.T) {
	p, b, _ := producerFixture(t)
	for i := 0; i < 2; i++ {
		before := len(b.events)
		if err := p.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		acquires, resolves := 0, 0
		for _, event := range b.events[before:] {
			if event == "acquire" {
				acquires++
			}
			if event == "resolve" {
				resolves++
			}
		}
		if acquires != 1 || resolves != 0 {
			t.Fatalf("no-work pass acquire=%d resolve=%d events=%v", acquires, resolves, b.events[before:])
		}
		if n, err := b.journal.CountSchedulerCapacity(t.Context(), b.root); err != nil || n != 0 {
			t.Fatalf("negative resolution consumed quota: %d %v", n, err)
		}
	}
}
func TestSchedulerProducer_ResolveBeforeEmptyScope(t *testing.T) {
	p, b, scope := producerFixture(t)
	request := daemonproto.SchedulerLeaseParams{Version: 2, Action: "acquire", ReservationID: "before-send", ProviderNamespace: b.ns, RepoRoot: b.root, ProducerID: "old-producer", Window: daemonproto.FrontierWindow{IDs: []string{"old-scope"}}}
	var err error
	request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	slot, _, err := b.journal.ReserveSchedulerCapacity(t.Context(), request, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.journal.MarkSchedulerLeaseIntent(t.Context(), slot); err != nil {
		t.Fatal(err)
	}
	scope.ids = nil
	if err = p.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	resolve, scopeAt := -1, -1
	for i, event := range b.events {
		if event == "resolve" {
			resolve = i
		}
		if event == "scope" {
			scopeAt = i
		}
	}
	for _, event := range b.events {
		if event == "acquire" {
			t.Fatal("empty scope acquired new work")
		}
	}
	if resolve < 0 || resolve >= scopeAt {
		body, _ := json.Marshal(b.events)
		t.Fatalf("empty scope skipped durable resolution: %s", body)
	}
	if n, err := b.journal.CountSchedulerCapacity(t.Context(), b.root); err != nil || n != 0 {
		t.Fatalf("cold R leaked quota: %d %v", n, err)
	}
}

func TestSchedulerProducer_ExecutionTimeout(t *testing.T) {
	for _, timeout := range []time.Duration{90 * time.Second, 40 * time.Millisecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("selected execution cap")
			f.deps.BootConfig.ExecutionTimeout = 30 * time.Second
			f.deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"engine": {Adapter: "fixture", ExecutionTimeout: &timeout}}
			cfg := daemon.DefaultConfig()
			cfg.MaxConcurrent = 1
			cfg.DispatchInterval = time.Hour
			cfg.SessionTimeout = time.Millisecond
			cfg.ExecutionTimeout = 30 * time.Second
			producer, e := daemon.NewProducer(*cfg, daemon.ProducerDeps{Service: dispatch.NewService(f.deps), Backend: f.deps.Enqueuer.(dispatch.SchedulerBackend), Scope: weftlocal.NewSDLCScopeProvider(f.plugin.Store())})
			if e != nil {
				t.Fatal(e)
			}
			if e = producer.Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			b, lease, a := f.clockedLease(t, nil)
			if lease.TaskID != id || lease.Contract.ExecutionTimeout != timeout || executor.EffectiveExecutionTimeout(*lease) != timeout {
				t.Fatalf("selected cap lost on worker lease: %+v", lease.Contract)
			}
			entered := make(chan time.Duration, 1)
			release := make(chan struct{})
			defer close(release)
			engine := nativeProducerEngine(func(ctx context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
				cap, ok := executor.ExecutionAttemptTimeout(ctx)
				if !ok || cap != timeout {
					return gate.StageOutput{}, errors.New("worker did not use selected attempt cap")
				}
				deadline, ok := ctx.Deadline()
				if !ok {
					return gate.StageOutput{}, errors.New("attempt lacks actual deadline")
				}
				entered <- time.Until(deadline)
				if timeout == 90*time.Second {
					return gate.StageOutput{Data: "long cap completes cooperatively"}, nil
				}
				select {
				case <-ctx.Done():
					return gate.StageOutput{}, ctx.Err()
				case <-release:
					return gate.StageOutput{}, errors.New("timer was bypassed")
				}
			})
			_, done := f.runOnce(t, b, lease, a, engine, nil)
			remaining := nativeAwait(t, entered)
			if timeout == 90*time.Second && (remaining < 80*time.Second || remaining > 91*time.Second) {
				t.Fatalf("worker timer used daemon/session default: %s", remaining)
			}
			out := nativeAwait(t, done)
			if timeout == 90*time.Second {
				if out.err != nil || !out.observation.Terminal.Confirmed || out.observation.Terminal.Kind != executor.TerminalReportComplete {
					t.Fatalf("short session cap leaked into execution: %+v %v", out.observation, out.err)
				}
			} else {
				var timed *executor.ExecutionTimeoutError
				if !errors.As(out.err, &timed) || timed.Timeout != timeout || !out.observation.Terminal.Confirmed || out.observation.Terminal.Kind != executor.TerminalReportFail {
					t.Fatalf("actual timer did not produce accepted timeout: %+v %v", out.observation, out.err)
				}
			}
			f.reconcile()
			if f.capacity() != 0 {
				t.Fatal("accepted timeout/completion left capacity reserved")
			}
		})
	}
}

func TestSchedulerProducer_Restart(t *testing.T) { nativeRestartCase(t) }

func TestSchedulerProducer_UndecidedDelivery(t *testing.T) { nativeUndecidedCase(t) }

func TestSchedulerProducer_WorkflowOnWorker(t *testing.T) {
	for _, kind := range []string{"native_gated", "widget", "missing_quest", "wrong_key", "widget_wrong_key"} {
		t.Run(kind, func(t *testing.T) { nativePayloadCase(t, kind) })
	}
}
