//go:build darwin || linux

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type startControlObserver struct{ execproc.ProcessObserver }

func (startControlObserver) Started(context.Context, execproc.ProcessIdentity) error { return nil }

func TestStartCompanionFIFOClock(t *testing.T) {
	const budget = 10 * time.Millisecond
	for _, phase := range []string{"Read", "Release", "ReadTimeout", "CancelBeforeStart", "CancelAfterStart", "CancelBeforeRelease"} {
		t.Run(phase, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s := newStartCohort(t)
				trace := &startTransport{cohort: s, worker: 1, started: make(chan time.Time, 1)}
				observer := startObserver{ProcessObserver: startControlObserver{}, trace: trace}
				bytesReady := make(chan struct{})
				read, wrote := make(chan context.Context, 1), make(chan string, 1)
				received, writeErr := make(chan error, 1), make(chan error, 1)
				done := startPeerIO(ctx, trace.started, s.peers, budget, func(ctx context.Context, data []byte) error {
					read <- ctx
					if phase == "ReadTimeout" || phase == "CancelAfterStart" {
						<-ctx.Done()
						return ctx.Err()
					}
					select {
					case <-bytesReady:
					case <-ctx.Done():
						return ctx.Err()
					}
					copy(data, "ready\n")
					return nil
				}, func(ctx context.Context, data []byte) error {
					wrote <- string(data)
					return ctx.Err()
				}, func(err error) { received <- err }, func(err error) { writeErr <- err })

				if phase == "Read" {
					<-time.After(2 * budget)
					synctest.Wait()
					select {
					case err := <-received:
						t.Fatalf("readiness completed before launch: %v", err)
					default:
					}
					if len(read) != 0 {
						t.Fatal("FIFO read started before launch")
					}
				}
				if phase == "CancelBeforeStart" {
					cancel()
					<-done
					if len(read)+len(received)+len(wrote) != 0 {
						t.Fatal("canceled pre-launch peer touched FIFO or published readiness")
					}
					return
				}
				start := time.Now()
				if err := observer.Started(ctx, execproc.ProcessIdentity{}); err != nil {
					t.Fatal(err)
				}
				close(bytesReady)
				readCtx := <-read
				if phase == "CancelAfterStart" {
					cancel()
					<-done
					if len(received)+len(wrote) != 0 {
						t.Fatal("canceled read published readiness or released peer")
					}
					return
				}
				if phase == "ReadTimeout" {
					if err := <-received; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != budget {
						t.Fatalf("read timeout = %v after %s, want deadline at %s", err, time.Since(start), budget)
					}
					<-done
					return
				}
				if err := <-received; err != nil {
					t.Fatalf("launched peer could not read: %v", err)
				}
				if deadline, ok := readCtx.Deadline(); !ok || !deadline.Equal(start.Add(budget)) {
					t.Fatalf("read deadline = %v, want launch plus %s", deadline, budget)
				}
				<-time.After(2 * budget)
				synctest.Wait()
				if len(wrote) != 0 {
					t.Fatal("FIFO write started before release")
				}
				if phase == "CancelBeforeRelease" {
					cancel()
					<-done
					if len(wrote) != 0 {
						t.Fatal("canceled parked peer wrote release")
					}
					return
				}
				close(s.peers)
				<-done
				select {
				case err := <-writeErr:
					t.Fatalf("authorized release inherited expired read clock: %v", err)
				default:
				}
				if len(wrote) != 1 || <-wrote != "finish\n" {
					t.Fatal("release did not write exactly one finish receipt")
				}
			})
		})
	}
}

func startControlBinding(task string) executor.LeaseBinding {
	return executor.LeaseBinding{
		TaskID: task, ExecutionID: "execution-" + task,
		Lease: executor.LeaseRef{Token: "fixture-token", Generation: "fixture-generation"},
	}
}

func startControlGrant(task string) *plugin.Response {
	binding := startControlBinding(task)
	return &plugin.Response{Result: json.RawMessage(fmt.Sprintf(
		`{"task_id":%q,"execution_id":%q,"lease_token":%q,"lease_generation":%q}`,
		task, binding.ExecutionID, binding.Lease.Token, binding.Lease.Generation))}
}

func startControlRenewal(binding executor.LeaseBinding, ttl time.Duration) (*plugin.Response, error) {
	now := time.Now()
	raw, err := json.Marshal(worker.LeaseRenewal{Lease: binding.Lease, ServerTime: now, ExpiresAt: now.Add(ttl)})
	return &plugin.Response{Result: raw}, err
}

func TestStartCompanionEarlyOutcome(t *testing.T) {
	const budget = 10 * time.Millisecond
	for _, outcome := range []string{"LeaseLoss", "RunError", "RollingTransient", "Silent", "ReadyAndFailure"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newStartCohort(t)
				s.certs["neighbor"] = &startCertificate{TaskID: "neighbor", Mode: "peer"}
				close(s.ready)
				close(s.admit[2]) // This control isolates one peer's outcome.
				binding := startControlBinding("neighbor")
				ctx := executor.WithLeaseBinding(t.Context(), binding)
				transient := daemonproto.RenewalTransientError(&executor.RenewalTransientError{Binding: binding, Category: "store_busy", Phase: "renewal_update"})
				renewals := 0
				trace := &startTransport{cohort: s, worker: 2, send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
					switch req.Method {
					case daemonproto.MethodWorkerLease:
						return startControlGrant(binding.TaskID), nil
					case daemonproto.MethodWorkerRenew:
						renewals++
						if outcome == "RollingTransient" && renewals == 1 {
							return startControlRenewal(binding, 4*time.Second)
						}
						return nil, transient
					default:
						return &plugin.Response{}, nil
					}
				}}
				if _, err := trace.Send(ctx, &plugin.Request{Method: daemonproto.MethodWorkerLease}); err != nil {
					t.Fatal(err)
				}

				type result struct {
					receipt int
					err     error
					elapsed time.Duration
				}
				done := make(chan result, 1)
				start := time.Now()
				if outcome != "ReadyAndFailure" {
					go func() {
						receipt, err := awaitStartReceipt(ctx, s, s.entered, budget)
						done <- result{receipt, err, time.Since(start)}
					}()
					synctest.Wait()
				}

				switch outcome {
				case "LeaseLoss", "RollingTransient", "ReadyAndFailure":
					req := &plugin.Request{Method: daemonproto.MethodWorkerRenew}
					if _, err := trace.Send(ctx, req); outcome == "RollingTransient" && err != nil {
						t.Fatal(err)
					}
					if outcome == "RollingTransient" {
						if _, err := trace.Send(ctx, req); err != transient {
							t.Fatalf("rolling refusal = %v, want transient", err)
						}
						s.entered <- 2
						break
					}
					data, err := json.Marshal(daemonproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{TaskID: binding.TaskID, ExecutionID: binding.ExecutionID, Lease: binding.Lease, Reason: "renewal_unavailable"}})
					if err != nil {
						t.Fatal(err)
					}
					_, _ = trace.Send(ctx, &plugin.Request{Method: daemonproto.MethodWorkerLeaseLost, Params: data})
				case "RunError":
					logger := slog.New(startLog{Handler: slog.NewTextHandler(io.Discard, nil), cohort: s})
					logger.Error("worker run failed", "task_id", binding.TaskID, "cause", errors.New("managed workspace refused before exec"))
				}
				if outcome == "ReadyAndFailure" {
					s.entered <- 2
					receipt, err := awaitStartReceipt(ctx, s, s.entered, budget)
					done <- result{receipt, err, time.Since(start)}
				}

				got := <-done
				switch outcome {
				case "RollingTransient":
					if got.err != nil || got.receipt != 2 {
						t.Fatalf("live peer's transient prevented readiness: %+v", got)
					}
					return
				case "Silent":
					if !errors.Is(got.err, context.DeadlineExceeded) || got.elapsed != budget {
						t.Fatalf("silent peer did not hit idle watchdog: %+v", got)
					}
					return
				}
				if got.elapsed != 0 {
					t.Fatalf("conclusive peer outcome took %s, want immediate delivery: %v", got.elapsed, got.err)
				}
				expected := []string{"peer 2", "task=neighbor"}
				if outcome == "RunError" {
					expected = append(expected, "worker run failed", "managed workspace refused before exec")
				} else {
					expected = append(expected, "worker_lease_lost", "renewal_unavailable", "store_busy", "renewal_update")
				}
				for _, part := range expected {
					if got.err == nil || !strings.Contains(got.err.Error(), part) {
						t.Fatalf("failure %v lacks %q", got.err, part)
					}
				}
				if got.receipt != 0 || startGateOpen(s.launch) || startGateOpen(s.peers) {
					t.Fatalf("failure advanced the cohort: %+v", got)
				}
			})
		})
	}
}

func TestStartCompanionPacesFreshAcquisition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 4 * time.Second
		const heartbeat = 250 * time.Millisecond
		const renewalWindow = ttl - 40*time.Millisecond
		s := newStartCohort(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for i := 1; i <= 3; i++ {
			task := fmt.Sprintf("peer-%d", i)
			s.certs[task] = &startCertificate{TaskID: task, Mode: "peer"}
		}
		competing, admitted := make(chan struct{}), make(chan struct{})
		bootstrap, confirm := make(chan struct{}), make(chan struct{})
		fresh := func(index int, onLease func(), onRenew func(context.Context) error) *startTransport {
			return &startTransport{cohort: s, worker: index, send: func(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
				if req.Method == daemonproto.MethodWorkerLease {
					onLease()
					return startControlGrant(fmt.Sprintf("peer-%d", index)), nil
				}
				if onRenew != nil {
					if err := onRenew(ctx); err != nil {
						return nil, err
					}
				}
				binding, _ := executor.LeaseBindingFromContext(ctx)
				return startControlRenewal(binding, ttl)
			}}
		}
		earlier := fresh(1, func() {}, nil)
		first := fresh(2, func() { close(admitted) }, func(ctx context.Context) error {
			if startGateOpen(bootstrap) {
				return nil // Post-readiness rolling renewal.
			}
			close(bootstrap)
			select {
			case <-confirm:
				return nil
			case <-competing:
				// The second startup is holding the writer. This acquisition
				// can no longer confirm its bootstrap within the window.
				<-ctx.Done()
				return ctx.Err()
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		second := fresh(3, func() { close(competing) }, nil)
		lease := &plugin.Request{Method: daemonproto.MethodWorkerLease}
		renew := &plugin.Request{Method: daemonproto.MethodWorkerRenew}
		close(s.ready)
		close(s.admit[1])
		if _, err := earlier.Send(ctx, lease); err != nil {
			t.Fatal(err)
		}
		earlierCtx := executor.WithLeaseBinding(ctx, startControlBinding("peer-1"))
		firstCtx := executor.WithLeaseBinding(ctx, startControlBinding("peer-2"))
		earlier.entered.Store(true)
		if _, err := earlier.Send(earlierCtx, renew); err != nil || <-s.renewals != 1 {
			t.Fatalf("earlier peer never started rolling renewals: %v", err)
		}
		close(s.admit[2])
		go func() { _, _ = second.Send(ctx, lease) }()
		go func() { _, _ = first.Send(ctx, lease) }()
		<-admitted
		synctest.Wait()
		renewal, stopRenewal := context.WithTimeout(firstCtx, renewalWindow)
		defer stopRenewal()
		result := make(chan error, 1)
		go func() { _, err := first.Send(renewal, renew); result <- err }()
		<-bootstrap
		<-time.After(heartbeat)
		if _, err := earlier.Send(earlierCtx, renew); err != nil {
			t.Fatalf("parked peer could not renew during the next startup: %v", err)
		}
		if !startGateOpen(competing) {
			close(confirm)
		}
		if err := <-result; err != nil {
			if len(s.entered) != 0 || len(s.renewals) != 0 || startGateOpen(s.launch) {
				t.Fatal("expired bootstrap advanced the fixture")
			}
			t.Fatalf("simultaneous fresh admission prevented bootstrap confirmation within %s: %v", renewalWindow, err)
		}
		if startGateOpen(competing) {
			t.Fatal("next peer acquired before readiness and renewal")
		}
		first.entered.Store(true)
		s.entered <- 2
		advanced := make(chan error, 1)
		go func() { advanced <- s.advancePeer(ctx, 2, startBarrierBudget) }()
		synctest.Wait()
		if startGateOpen(competing) {
			t.Fatal("readiness alone admitted the next peer")
		}
		if _, err := first.Send(firstCtx, renew); err != nil {
			t.Fatal(err)
		}
		if err := <-advanced; err != nil {
			t.Fatal(err)
		}
		<-competing
	})
}

func TestStartCompanionAcquiresTargetLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStartCohort(t)
		s.certs["target"] = &startCertificate{TaskID: "target", Mode: "proven"}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		close(s.ready)
		s.entered <- 7

		forwarded := make(chan struct{})
		target := &startTransport{cohort: s, worker: 0, send: func(context.Context, *plugin.Request) (*plugin.Response, error) {
			close(forwarded)
			return startControlGrant("target"), nil
		}}
		granted, advanced := make(chan error, 1), make(chan error, 1)
		go func() { advanced <- s.advancePeer(ctx, 7, startBarrierBudget) }()
		go func() {
			_, err := target.Send(ctx, &plugin.Request{Method: daemonproto.MethodWorkerLease})
			granted <- err
		}()
		synctest.Wait()
		if startGateOpen(forwarded) || s.certs["target"].Grants != 0 || !s.target.attemptEntry.IsZero() {
			t.Fatal("worker 0 acquired or entered an attempt before peer 7's final renewal")
		}
		if s.target.waitEntry.IsZero() {
			t.Fatal("target never reached its poll gate")
		}
		s.renewals <- 7
		if err := <-advanced; err != nil {
			t.Fatal(err)
		}
		<-forwarded
		if err := <-granted; err != nil {
			t.Fatal(err)
		}
		lease := executor.TaskLease{TaskID: "target", Contract: executor.TaskContract{ExecutionTimeout: time.Minute}}
		attempt, stop := context.WithTimeout(ctx, executor.EffectiveExecutionTimeout(lease))
		defer stop()
		if err := s.checkTargetLaunch(attempt, lease); err != nil {
			t.Fatal(err)
		}
		p := s.target
		if p.frontier.IsZero() || p.forwarded.Before(p.frontier) || p.firstGrant.Before(p.forwarded) ||
			p.attemptEntry.Before(p.firstGrant) || p.outcome != "already_open" ||
			p.checkExit.Sub(p.attemptEntry) != 0 || p.deadline.Sub(p.checkExit) != time.Minute {
			t.Fatal("target ordering or attempt deadline telemetry is wrong")
		}
	})
}
