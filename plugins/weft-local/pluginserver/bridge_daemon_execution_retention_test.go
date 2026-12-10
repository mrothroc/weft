package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSettledExecutionsBoundedAndFailClosed(t *testing.T) {
	t.Parallel()
	b := &daemonWorkerBackend{binding: &workerBinding{root: "/root", workerID: "worker"}}
	acquire := func(task string) executor.LeaseBinding {
		t.Helper()
		run := executor.RunBinding{RunID: task, Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: executor.LeaseRef{Token: task, Generation: "1"}}
		lease := executor.TaskLease{TaskID: task, LeaseToken: task, LeaseGeneration: "1", TaskSpec: json.RawMessage(`{}`), Run: run}
		if err := b.bindExecution(context.Background(), &lease, "row", "1"); err != nil {
			t.Fatal(err)
		}
		return executor.LeaseBinding{Run: run, ExecutionID: lease.ExecutionID, TaskID: task, Lease: executor.LeaseRef{Token: task, Generation: "1"}}
	}
	active := acquire("active")
	pending := acquire("pending")
	capture := b.executions[pending.ExecutionID]
	capture.lost = executor.LeaseLossExpired
	b.executions[pending.ExecutionID] = capture
	first := acquire("first")
	b.settleExecution(executor.WithLeaseBinding(context.Background(), first))
	var last executor.LeaseBinding
	for i := 0; i < 300; i++ {
		last = acquire(fmt.Sprintf("task-%d", i))
		b.settleExecution(executor.WithLeaseBinding(context.Background(), last))
	}
	if len(b.executions) > 258 {
		t.Fatalf("settled execution retention is unbounded: %d entries", len(b.executions))
	}
	if _, ok := b.executions[active.ExecutionID]; !ok {
		t.Fatal("evicted active execution")
	}
	if _, ok := b.executions[pending.ExecutionID]; !ok {
		t.Fatal("evicted pending loss cleanup")
	}
	if _, ok := b.executions[first.ExecutionID]; ok {
		t.Fatal("oldest settled execution not evicted")
	}
	ctx := executor.WithLeaseBinding(context.Background(), first)
	_, err := b.executionContext(ctx, daemonproto.BindingFromContext(ctx), first.TaskID)
	var lost *executor.LeaseLostError
	if !errors.As(daemonproto.DecodeLeaseLossError(ctx, err), &lost) || lost.Loss.Reason != executor.LeaseLossNotFound {
		t.Fatalf("evicted execution admitted writes: %v", err)
	}
	_, err = b.executionContext(context.Background(), daemonproto.WorkerExecutionBinding{}, first.TaskID)
	if !errors.As(daemonproto.DecodeLeaseLossError(context.Background(), err), &lost) || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable {
		t.Fatalf("eviction reopened legacy unbound writes: %v", err)
	}
	recent := b.executions[last.ExecutionID]
	recent.lost = executor.LeaseLossOwnerMismatch
	b.executions[last.ExecutionID] = recent
	recentCtx := executor.WithLeaseBinding(context.Background(), last)
	_, err = b.executionContext(recentCtx, daemonproto.BindingFromContext(recentCtx), last.TaskID)
	if !errors.As(daemonproto.DecodeLeaseLossError(recentCtx, err), &lost) || lost.Loss.Reason != executor.LeaseLossOwnerMismatch {
		t.Fatalf("recent loss forgotten: %v", err)
	}
}

func TestExecutionSettlementExactAndIdempotent(t *testing.T) {
	t.Parallel()
	b := &daemonWorkerBackend{executions: map[string]workerExecution{}}
	binding := executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "token"}}
	b.executions[binding.ExecutionID] = workerExecution{binding: binding}
	foreign := binding
	foreign.Lease.Token = "foreign"
	b.settleExecution(executor.WithLeaseBinding(context.Background(), foreign))
	if b.executions[binding.ExecutionID].settled || len(b.settledExecutions) != 0 {
		t.Fatal("foreign reference settled execution")
	}
	for i := 0; i < 300; i++ {
		b.settleExecution(executor.WithLeaseBinding(context.Background(), binding))
	}
	if len(b.settledExecutions) != 1 || !b.executions[binding.ExecutionID].settled {
		t.Fatal("duplicate settlement grows retention FIFO")
	}
}

func TestBindExecutionOptionalTaskSpec(t *testing.T) {
	t.Parallel()
	for _, raw := range []json.RawMessage{nil, {}, json.RawMessage(`{}`), json.RawMessage(`null`)} {
		b := &daemonWorkerBackend{binding: &workerBinding{root: "/root", workerID: "worker"}}
		lease := executor.TaskLease{TaskID: "task", LeaseToken: "token", LeaseGeneration: "1", TaskSpec: raw, Run: executor.RunBinding{RunID: "task", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}}
		if err := b.bindExecution(context.Background(), &lease, "row", "1"); err != nil {
			t.Fatalf("optional task spec rejected: raw=%q err=%v", raw, err)
		}
		capture, ok := b.executions[lease.ExecutionID]
		if !ok || lease.ExecutionID == "" || capture.binding.TaskID != "task" || capture.sessionID != "" || string(lease.TaskSpec) != string(raw) {
			t.Fatal("optional spec lost execution binding or was rewritten")
		}
	}
	b := &daemonWorkerBackend{}
	lease := executor.TaskLease{TaskID: "task", LeaseToken: "token", LeaseGeneration: "1", TaskSpec: json.RawMessage(`{`), Run: executor.RunBinding{RunID: "task", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: executor.LeaseRef{Token: "token", Generation: "1"}}}
	if err := b.bindExecution(context.Background(), &lease, "row", "1"); err == nil || len(b.executions) != 0 {
		t.Fatal("malformed nonempty spec silently accepted")
	}
}
