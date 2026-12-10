//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type mutationLossRequestKey struct{}

type mutationAdmissionBarrier struct {
	*sqlite.SQLiteStore
	mutationEntered chan struct{}
	mutationRelease chan struct{}
	lossEntered     chan struct{}
	lossRelease     chan struct{}
	mutationOnce    sync.Once
	lossOnce        sync.Once
}

func (s *mutationAdmissionBarrier) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if marked, _ := ctx.Value(mutationLossRequestKey{}).(bool); marked {
		s.lossOnce.Do(func() { close(s.lossEntered) })
		select {
		case <-s.lossRelease:
		case <-ctx.Done():
			return ctx.Err()
		}
	} else {
		s.mutationOnce.Do(func() {
			close(s.mutationEntered)
			select {
			case <-s.mutationRelease:
			case <-ctx.Done():
			}
		})
	}
	return s.SQLiteStore.WithTx(ctx, fn)
}

func TestMutationRootAdmissionBeforeCallback(t *testing.T) {
	for _, change := range []string{"loss", "missing", "binding", "worker", "root", "storage-ref", "registration", "registered"} {
		t.Run(change, func(t *testing.T) {
			f := newPoolStateFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			barrier := &mutationAdmissionBarrier{SQLiteStore: f.store, mutationEntered: make(chan struct{}), mutationRelease: make(chan struct{}), lossEntered: make(chan struct{}), lossRelease: make(chan struct{})}
			f.b.store = barrier
			var mutationOnce, lossOnce sync.Once
			releaseMutation := func() { mutationOnce.Do(func() { close(barrier.mutationRelease) }) }
			releaseLoss := func() { lossOnce.Do(func() { close(barrier.lossRelease) }) }
			var entries atomic.Int32
			done, finished := make(chan error, 1), make(chan struct{})
			raw := redispatchRaceJSON(t, f.params(1, "begin_visit"))
			go func() {
				defer close(finished)
				request, release := f.b.beginWorkerRequest(ctx)
				defer release()
				_, err := f.b.mutateExecution(request, raw, "run_state", func(*daemonWorkerBackend, context.Context, json.RawMessage) (json.RawMessage, error) {
					entries.Add(1)
					return nil, nil
				})
				done <- err
			}()
			var lossFinished chan struct{}
			defer func() {
				cancel()
				releaseMutation()
				releaseLoss()
				<-finished
				if lossFinished != nil {
					<-lossFinished
				}
			}()
			select {
			case <-barrier.mutationEntered:
			case err := <-done:
				t.Fatal("mutation did not reach post-capture barrier", err)
			case <-ctx.Done():
				t.Fatal("mutation capture barrier timed out")
			}
			if change == "loss" {
				lossFinished = make(chan struct{})
				lossRaw := redispatchRaceJSON(t, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.lease.TaskID, Lease: f.lease.Run.Lease, Reason: executor.LeaseLossCancelled}, ProcessDrain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "mutation-loss", NotStarted: true, DrainKnown: true}}}})
				go func() {
					defer close(lossFinished)
					_, _ = f.b.handleLeaseLost(context.WithValue(ctx, mutationLossRequestKey{}, true), lossRaw)
				}()
				select {
				case <-barrier.lossEntered:
				case <-ctx.Done():
					t.Fatal("production root loss latch not witnessed")
				}
			} else {
				f.b.mu.Lock()
				current := f.b.executions[f.lease.ExecutionID]
				switch change {
				case "missing":
					delete(f.b.executions, f.lease.ExecutionID)
				case "binding":
					current.binding.ExecutionID = "different-execution"
				case "worker":
					current.workerID = "different-worker"
				case "root":
					current.root = "different-root"
				case "storage-ref":
					current.storageRef.Generation = "2"
				case "registration":
					replacement := *f.b.binding
					f.b.binding = &replacement
				case "registered":
					f.b.registered = false
				}
				if change != "missing" {
					f.b.executions[f.lease.ExecutionID] = current
				}
				f.b.mu.Unlock()
			}
			releaseMutation()
			select {
			case err := <-done:
				if err == nil {
					t.Error("changed root admission must refuse acknowledgment")
				}
			case <-ctx.Done():
				t.Fatal("mutation did not drain after root change")
			}
			if entries.Load() != 0 {
				t.Errorf("changed root admission must prevent callback entry: got %d", entries.Load())
			}
			if revision := f.revision(t); revision != 1 {
				t.Errorf("root refusal changed physical Apply revision: %d", revision)
			}
		})
	}
}

func TestMutationNonterminalContextPermission(t *testing.T) {
	for _, kind := range []string{"run_state", "artifact"} {
		t.Run(kind, func(t *testing.T) {
			f := newPoolStateFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			want, _ := ctx.Deadline()
			var params any = f.params(1, "begin_visit")
			if kind == "artifact" {
				params = hostproto.WorkerArtifactParams{WorkerExecutionBinding: redispatchRaceBinding(f.lease), Version: 1, Request: json.RawMessage(`{}`)}
			}
			entered := false
			_, err := f.b.mutateExecution(ctx, redispatchRaceJSON(t, params), kind, func(_ *daemonWorkerBackend, body context.Context, _ json.RawMessage) (json.RawMessage, error) {
				entered = true
				got, ok := body.Deadline()
				if !ok || !got.Equal(want) {
					t.Error("non-terminal callback must retain incoming deadline")
				}
				return nil, nil
			})
			if err != nil || !entered {
				t.Fatalf("healthy non-terminal callback refused: entered=%t err=%v", entered, err)
			}
		})
	}
}

func TestMutationCampaignBoundaries(t *testing.T) {
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	t.Run("healthy", func(t *testing.T) {
		var c mutationCampaign
		if !c.admit(context.Background(), now.Add(time.Hour)) || c.active || !c.until.IsZero() {
			t.Fatal("healthy callbacks must not acquire a retry deadline")
		}
	})
	t.Run("attempts", func(t *testing.T) {
		var c mutationCampaign
		at := now
		for _, want := range []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond} {
			delay, ok := c.next(context.Background(), at)
			if !ok || delay != want {
				t.Fatalf("retry campaign must bound starts and backoffs: delay=%s allowed=%t", delay, ok)
			}
			at = at.Add(delay)
		}
		if _, ok := c.next(context.Background(), at); ok || c.extra != 3 {
			t.Fatal("retry campaign must bound starts and backoffs")
		}
		if !c.until.Equal(now.Add(250 * time.Millisecond)) {
			t.Fatal("retry campaign must preserve one immutable ceiling")
		}
	})
	t.Run("callback-admission", func(t *testing.T) {
		var c mutationCampaign
		if _, ok := c.next(context.Background(), now); !ok {
			t.Fatal("live campaign did not admit its first backoff")
		}
		if c.admit(context.Background(), now.Add(250*time.Millisecond)) {
			t.Fatal("expired campaign must not admit a callback")
		}
		if _, ok := c.next(context.Background(), now.Add(251*time.Millisecond)); ok {
			t.Fatal("expired campaign must not admit another attempt")
		}
	})
	t.Run("operation-deadline", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(25*time.Millisecond))
		defer cancel()
		var c mutationCampaign
		if delay, ok := c.next(ctx, now); !ok || delay != 10*time.Millisecond {
			t.Fatal("earlier operation ceiling must admit a fitting backoff")
		}
		if _, ok := c.next(ctx, now.Add(10*time.Millisecond)); ok {
			t.Fatal("backoff that cannot fit must not start an attempt")
		}
		if !c.until.Equal(now.Add(25 * time.Millisecond)) {
			t.Fatal("retry campaign must retain the earlier operation deadline")
		}
	})
	t.Run("exact-boundary", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(context.Background(), now.Add(10*time.Millisecond))
		defer cancel()
		var c mutationCampaign
		if _, ok := c.next(ctx, now); ok || c.extra != 0 {
			t.Fatal("backoff that cannot fit must not start an attempt")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var c mutationCampaign
		if _, ok := c.next(ctx, now); ok || c.admit(ctx, now) {
			t.Fatal("canceled campaign must admit no work")
		}
	})
}

type mutationProtocolFault struct{ code int }

func (e *mutationProtocolFault) Error() string { return fmt.Sprintf("protocol store fault %d", e.code) }
func (e *mutationProtocolFault) Code() int     { return e.code }

func TestMutationOwnedCauseEnvelopes(t *testing.T) {
	busy, permanent := &mutationProtocolFault{261}, &mutationProtocolFault{11}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"owned-internal", retainMutationCause(workerProtocolError("INTERNAL", "unchanged"), busy), true},
		{"owned-unavailable", retainMutationCause(workerProtocolError(hostproto.CodeReportUnavailable, "unchanged"), busy), true},
		{"bare-internal", workerProtocolError("INTERNAL", "database is locked"), false},
		{"refused", retainMutationCause(workerProtocolError(hostproto.CodeReportRefused, "unchanged"), busy), false},
		{"conflict", retainMutationCause(workerProtocolError("CONFLICT", "unchanged"), busy), false},
		{"permanent-first", retainMutationCause(workerProtocolError("INTERNAL", "unchanged"), errors.Join(permanent, busy)), false},
		{"permanent-last", retainMutationCause(workerProtocolError("INTERNAL", "unchanged"), errors.Join(busy, permanent)), false},
		{"typed-nil", (*workerProtocolCause)(nil), false},
		{"definite-loss", &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}, Err: busy}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sqlite.MutationBusyCause(mutationStoreCause(tc.err)); got != tc.want {
				t.Fatalf("wire metadata must not discard permanent or refusal causes: got %t want %t", got, tc.want)
			}
		})
	}
	selected := workerProtocolError("INTERNAL", "unchanged envelope")
	first := retainMutationCause(selected, busy)
	retained := retainMutationCause(first, permanent)
	var before, after *transport.ProtocolError
	if !errors.As(selected, &before) || !errors.As(retained, &after) || before != after || retained.Error() != selected.Error() {
		t.Fatal("cause retention must preserve the selected protocol envelope")
	}
	if !errors.Is(retained, busy) || !errors.Is(retained, permanent) {
		t.Fatal("cause retention must preserve every existing private cause")
	}
	if sqlite.MutationBusyCause(mutationStoreCause(retained)) {
		t.Fatal("permanent private sibling must veto replay")
	}
}

func TestMutationCallbackReplayAllowlist(t *testing.T) {
	for _, kind := range []string{"progress", "complete", "fail", "escalate", "ack", "output", "gate", "workflow", "artifact", "lock", "unlock"} {
		want := kind == "progress" || kind == "complete" || kind == "fail" || kind == "escalate"
		if got := mutationCallbackReplayable(kind, nil); got != want {
			t.Errorf("callback replay allowlist must exclude independent effects: kind=%s replay=%t", kind, got)
		}
	}
	for _, operation := range []string{"context", "load", "lookup", "apply", "unknown"} {
		want := operation == "context" || operation == "load" || operation == "lookup"
		if got := mutationCallbackReplayable("run_state", &public.WorkerRunStateParams{Operation: operation}); got != want {
			t.Errorf("callback replay allowlist must exclude independent effects: operation=%s replay=%t", operation, got)
		}
	}
}

func TestMutationRootAdmissionHelper(t *testing.T) {
	for _, checkpoint := range []string{"before-attempt", "before-callback"} {
		for _, change := range []string{"healthy", "canonical", "loss", "missing", "binding", "worker", "root", "storage-ref", "registration", "registered"} {
			t.Run(checkpoint+"/"+change, func(t *testing.T) {
				f := newPoolStateFixture(t)
				f.b.mu.Lock()
				fixed := f.b.binding
				frozen := f.b.executions[f.lease.ExecutionID]
				f.b.mu.Unlock()
				var finishLoss func()
				if change == "loss" {
					ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
					barrier := &mutationAdmissionBarrier{SQLiteStore: f.store, lossEntered: make(chan struct{}), lossRelease: make(chan struct{})}
					f.b.store = barrier
					finished := make(chan struct{})
					raw := redispatchRaceJSON(t, public.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: f.lease.ExecutionID, TaskID: f.lease.TaskID, Lease: f.lease.Run.Lease, Reason: executor.LeaseLossCancelled}, ProcessDrain: &public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "helper-loss", NotStarted: true, DrainKnown: true}}}})
					go func() {
						defer close(finished)
						_, _ = f.b.handleLeaseLost(context.WithValue(ctx, mutationLossRequestKey{}, true), raw)
					}()
					finishLoss = func() { cancel(); close(barrier.lossRelease); <-finished }
					defer finishLoss()
					select {
					case <-barrier.lossEntered:
					case <-ctx.Done():
						t.Fatal("root helper control did not witness production loss latch")
					}
				} else {
					f.b.mu.Lock()
					current := f.b.executions[f.lease.ExecutionID]
					switch change {
					case "canonical":
						current.binding = current.binding.Canonical()
					case "missing":
						delete(f.b.executions, f.lease.ExecutionID)
					case "binding":
						current.binding.ExecutionID = "successor"
					case "worker":
						current.workerID = "successor"
					case "root":
						current.root = "successor"
					case "storage-ref":
						current.storageRef.Generation = "2"
					case "registration":
						replacement := *fixed
						f.b.binding = &replacement
					case "registered":
						f.b.registered = false
					}
					if change != "missing" {
						f.b.executions[f.lease.ExecutionID] = current
					}
					f.b.mu.Unlock()
				}
				entries := 0
				if f.b.revalidateMutation(fixed, frozen) == nil {
					entries++
				}
				want := 0
				if change == "healthy" || change == "canonical" {
					want = 1
				}
				if entries != want {
					t.Fatalf("root admission helper must consult current capture registration and loss: entries=%d want %d", entries, want)
				}
			})
		}
	}
}
