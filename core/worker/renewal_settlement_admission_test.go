package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestRenewalSettlementAfterExhaustionRejectsNewCalls(t *testing.T) {
	for _, prepare := range []bool{false, true} {
		name := "beginTerminal"
		if prepare {
			name = "Prepare"
		}
		t.Run(name, func(t *testing.T) {
			r := &campaignRenewer{}
			c, watchdog, _ := newCampaignController(t, r)
			h := c.handle
			w := NewWorkerLoop(r, nil, nil, nil, nil, nil, WorkerIdentity{}, 1, time.Second, time.Second)
			w.runs.handles[h.binding.ExecutionID] = h
			defer delete(w.runs.handles, h.binding.ExecutionID)
			w.renewLiveLeases()
			waitPoolRenewalIdle(t, c)
			if r.calls.Load() != 5 || h.LossError() != nil {
				t.Fatalf("campaign did not exhaust without loss: calls=%d loss=%v", r.calls.Load(), h.LossError())
			}
			h.mu.Lock()
			pending := h.attemptDone
			h.mu.Unlock()
			if pending != nil || c.queued.Load() {
				t.Fatal("completed campaign did not release admission slot")
			}
			if prepare {
				_, err := h.Prepare(h.Context(), executor.PreparedOutcome{Binding: h.Binding(), Reports: []executor.TerminalPayload{{Kind: executor.TerminalReportComplete}}}, time.Now().Add(executor.TerminalDrainBudget))
				if err != nil {
					t.Fatal(err)
				}
			} else if err := h.beginTerminal(executor.TerminalReportComplete); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				w.renewLiveLeases()
				if err := signalRunLeaseRenewal(h, nil); err != nil {
					t.Fatal(err)
				}
			}
			if h.Active() || r.calls.Load() != 5 || c.queued.Load() || h.LossError() != nil || watchdog.stopped.Load() {
				t.Fatal("settlement admitted another provider call or changed authority")
			}
		})
	}
}

func TestAuthorityReadTransientDenialDoesNotRevokeHandle(t *testing.T) {
	r := &campaignRenewer{}
	c, watchdog, _ := newCampaignController(t, r)
	h := c.handle
	cause := &executor.RenewalTransientError{Binding: h.Binding(), Category: "store_busy", Phase: "authority_read"}
	calls := 0
	err := h.ordinary(context.WithoutCancel(h.Context()), func(context.Context) error { calls++; return cause })
	if err != cause || calls != 1 || h.LossError() != nil || h.Check() != nil || watchdog.stopped.Load() {
		t.Fatal("effect error was retried, hidden or treated as lease loss")
	}
	refusal := &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: h.binding.ExecutionID, TaskID: h.binding.TaskID, Lease: h.binding.Lease, Reason: executor.LeaseLossRenewalRefused}}
	if err := h.ordinary(h.Context(), func(context.Context) error { return refusal }); !errors.Is(err, executor.ErrLeaseLost) || h.LossError() == nil {
		t.Fatal("matching effect refusal did not revoke")
	}
	if err := h.ordinary(context.WithoutCancel(h.Context()), func(context.Context) error { calls++; return nil }); !errors.Is(err, executor.ErrLeaseLost) || calls != 1 {
		t.Fatal("real effect loss admitted a write")
	}
}
