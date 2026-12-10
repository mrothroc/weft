package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestLeaseHandleOutcomeArbitrationBaseline(t *testing.T) {
	for _, phase := range []string{"active", "prepared_pending", "rejected_pair", "prepared_complete", "legacy_complete", "legacy_continuation", "retired"} {
		for _, source := range []string{"parent_cancel", "provider_cancel", "heartbeat", "renewal"} {
			t.Run(phase+"/"+source, func(t *testing.T) {
				parent, cancel := context.WithCancel(context.Background())
				defer cancel()
				var released, published atomic.Int32
				observed := make(chan executor.LeaseLoss, 1)
				h := newLeaseHandle(parent, lossTestBinding(), func() { released.Add(1) }, func(loss executor.LeaseLoss) {
					published.Add(1)
					observed <- loss
				})
				defer h.Retire()
				if phase == "prepared_pending" || phase == "prepared_complete" {
					reports := []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}
					if _, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: reports}, time.Now().Add(time.Second)); err != nil {
						t.Fatal(err)
					}
				}
				if phase == "rejected_pair" {
					_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportFail}, {Kind: executor.TerminalReportEscalate}}}, time.Now().Add(time.Second))
					if err == nil || h.delivery != nil || !h.Active() {
						t.Fatal("report continuation acquired readiness")
					}
				}
				if phase == "prepared_complete" || phase == "legacy_complete" || phase == "legacy_continuation" {
					kind := executor.TerminalReportComplete
					if phase == "legacy_continuation" {
						kind = executor.TerminalReportFail
					}
					if err := h.beginTerminal(kind); err != nil {
						t.Fatal(err)
					}
					if err := h.ConfirmTerminal(); err != nil {
						t.Fatal(err)
					}
					if phase == "legacy_continuation" {
						if err := h.beginTerminal(executor.TerminalReportEscalate); err == nil {
							t.Fatal("report continuation admitted")
						}
					}
				}
				if phase == "retired" {
					h.Retire()
				}
				cause := errors.New("captured loss cause")
				reason := executor.LeaseLossHeartbeatRefused
				switch source {
				case "parent_cancel":
					reason = executor.LeaseLossCancelled
					cancel()
					// LossError synchronizes the local-stop observation without sleeps.
					_ = h.LossError()
				case "provider_cancel":
					reason = executor.LeaseLossCancelled
					h.Lose(reason, cause)
				case "heartbeat":
					h.Lose(reason, cause)
				case "renewal":
					reason = executor.LeaseLossRenewalRefused
					h.loseRenewal(reason, cause)
				}
				wantLoss := phase == "active" || phase == "prepared_pending" || phase == "rejected_pair"
				if source == "parent_cancel" && phase == "prepared_pending" {
					wantLoss = false
				}
				loss := h.LossError()
				if errors.Is(loss, executor.ErrLeaseLost) != wantLoss {
					t.Fatalf("loss arbitration changed: got %v, want loss=%v", loss, wantLoss)
				}
				if wantLoss {
					select {
					case <-h.observed:
					case <-time.After(2 * time.Second):
						t.Fatal("winning loss did not finish observation")
					}
					var captured *executor.LeaseLostError
					if !errors.As(loss, &captured) || captured.Loss.Reason != reason || captured.Loss.Lease != h.Binding().Lease || captured.Loss.ExecutionID != h.Binding().ExecutionID || captured.Loss.TaskID != h.Binding().TaskID {
						t.Fatalf("loss changed captured identity/reason: %v", loss)
					}
					if source != "parent_cancel" && !errors.Is(loss, cause) {
						t.Fatal("loss discarded original cause")
					}
					if published.Load() != 1 || released.Load() != 1 || !errors.Is(context.Cause(h.Context()), executor.ErrLeaseLost) {
						t.Fatal("winning loss did not cancel/release/publish once")
					}
					if got := <-observed; got.ExecutionID != captured.Loss.ExecutionID || got.TaskID != captured.Loss.TaskID || got.Lease != captured.Loss.Lease || got.Reason != captured.Loss.Reason || !got.ObservedAt.Equal(captured.Loss.ObservedAt) {
						t.Fatalf("published loss = %+v, want %+v", got, captured.Loss)
					}
					if err := h.ConfirmTerminal(); !errors.Is(err, executor.ErrLeaseLost) {
						t.Fatalf("confirmation erased prior loss: %v", err)
					}
				} else if published.Load() != 0 || (phase != "retired" && released.Load() != 0) || errors.Is(context.Cause(h.Context()), executor.ErrLeaseLost) {
					t.Fatal("ignored late loss published revocation or released permit")
				}
				wantCleanup := phase == "prepared_complete" || phase == "legacy_complete" || phase == "legacy_continuation"
				if h.CanCleanup() != wantCleanup {
					t.Fatalf("cleanup authority changed: got %v, want %v", h.CanCleanup(), wantCleanup)
				}
				if wantLoss && h.Lose(executor.LeaseLossOwnerMismatch, cause) {
					t.Fatal("second loss replaced the winning loss")
				}
				h.Retire()
				h.Retire()
				if released.Load() != 1 {
					t.Fatalf("retirement released permit %d times", released.Load())
				}
			})
		}
	}
}
