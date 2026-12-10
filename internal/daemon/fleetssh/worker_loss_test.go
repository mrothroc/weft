//go:build darwin || linux

package fleetssh

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	joint "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor/executortest"
)

type engineEntry chan string

func (e engineEntry) Write(p []byte) (int, error) {
	select {
	case e <- string(p):
	default:
	}
	return len(p), nil
}

func TestWorkerChannelLossDoesNotProveDrain(t *testing.T) {
	engine := filepath.Join(t.TempDir(), "fake-engine")
	executortest.WriteFakeEngine(t, engine, "#!/bin/sh\nprintf '%s\\n' \"$$\"\nexec /bin/sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	a := &fleetAuthority{disconnected: make(chan SessionBinding, 4)}
	type execution struct {
		ctx      context.Context
		lease    *executor.TaskLease
		deadline time.Time
	}
	ready := make(chan execution, 1)
	server, serverDone, peerDone := openWorkerSession(t, ctx, a, func(peer PeerSession) error {
		relay := newRelay(ctx, peer, 2)
		client := newWorkerClient(relay, fleetSelection, time.Now)
		lease, err := client.LeaseTask(ctx)
		if err != nil {
			return fmt.Errorf("lease before channel loss: %w", err)
		}
		bound := bindingContext(ctx, lease)
		start := time.Now()
		renewed, err := client.RenewLease(bound, lease.Run.Lease)
		if err != nil {
			return fmt.Errorf("confirm authority before channel loss: %w", err)
		}
		if err := client.AckTask(bound, lease.Run.Lease.Token); err != nil {
			return fmt.Errorf("ack before channel loss: %w", err)
		}
		// Independent upper bound. The worker must stop even in the stricter
		// window that subtracts its safety margin.
		deadline := start.Add(renewed.FleetRemaining - renewed.FleetRemaining/100)
		ready <- execution{relay.Context(), lease, deadline}
		<-relay.Context().Done()
		if cause := context.Cause(relay.Context()); !errors.Is(cause, executor.ErrLeaseLost) {
			return fmt.Errorf("channel loss did not cancel effect admission with lease loss: %w", cause)
		}
		if err := client.Progress(bound, lease.Run.Lease.Token, 60, "after loss"); !errors.Is(err, executor.ErrLeaseLost) {
			return fmt.Errorf("effect after channel loss did not return lease loss: %w", err)
		}
		return nil
	})
	var running execution
	select {
	case running = <-ready:
	case err := <-peerDone:
		t.Fatalf("worker failed before entering the channel-loss scenario: %v", err)
	case <-ctx.Done():
		t.Fatal("worker never confirmed authority")
	}
	entry := make(engineEntry, 1)
	type observedStop struct {
		result execproc.Result
		at     time.Time
	}
	engineDone := make(chan observedStop, 1)
	engineCtx, stopEngine := context.WithCancel(running.ctx)
	defer stopEngine()
	go func() {
		result := execproc.Run(engineCtx, execproc.Spec{Binary: engine, StdoutTee: entry})
		engineDone <- observedStop{result, time.Now()}
	}()
	pidText := waitWorkerResult(t, ctx, entry, "fake engine entry")
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil || pid <= 0 || syscall.Kill(pid, 0) != nil {
		t.Fatal("fake engine did not supply an independently observable live PID")
	}
	select {
	case <-engineDone:
		t.Fatal("fake engine exited before the channel was severed")
	default:
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	stop := waitWorkerResult(t, ctx, engineDone, "fake engine cancellation")
	if stop.result.Class != execproc.Cancelled || stop.at.After(running.deadline) || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Fatalf("running engine did not stop by the last confirmed bound: class=%v elapsed past bound=%s", stop.result.Class, stop.at.Sub(running.deadline))
	}
	if err := waitWorkerResult(t, ctx, peerDone, "closed worker effect admission"); err != nil {
		t.Fatal(err)
	}
	_ = waitWorkerResult(t, ctx, serverDone, "coordinator exit after channel loss")
	disconnected := waitWorkerResult(t, ctx, a.disconnected, "exact disconnect fence")
	calls, held, drainReports := a.snapshot()
	if held.owner != disconnected || !held.fenced || held.expiry != fixtureTTL || drainReports != 0 || len(calls) != 3 {
		t.Fatal("EOF must fence the exact grant without releasing it early or reporting process drain")
	}

	wire, newID, closeNew := rawWorkerPeer(t, ctx, a)
	defer closeNew()
	if newID == disconnected.Instance {
		t.Fatal("channel replacement inherited the disconnected session")
	}
	a.advance(fixtureTTL-time.Nanosecond, false)
	if result := rawWorkerLease(t, ctx, wire); !result.NoWork || result.Grant != nil {
		t.Fatal("disconnected grant was released before its original expiry")
	}
	a.advance(time.Nanosecond, false)
	if result := rawWorkerLease(t, ctx, wire); !result.NoWork || result.Grant != nil {
		t.Fatal("expiry and EOF were treated as process settlement")
	}
	a.advance(0, true) // Independent native/effect settlement, outside the SSH channel.
	regrant := rawWorkerLease(t, ctx, wire)
	if regrant.Grant == nil {
		t.Fatal("authority did not regrant after expiry and independent settlement")
	}
	lease := regrant.Grant.ToTaskLease()
	if lease.Run.Attempt <= running.lease.Run.Attempt || lease.Run.Lease.Generation == running.lease.Run.Lease.Generation {
		t.Fatal("regrant did not advance attempt and generation")
	}
	replayWire, _, closeReplay := rawWorkerPeer(t, ctx, a)
	defer closeReplay()
	old := joint.BindingFromContext(bindingContext(ctx, running.lease))
	late := joint.WorkerCompleteParams{WorkerExecutionBinding: old, LeaseToken: old.Lease.Token}
	before, _, _ := a.snapshot()
	res := exchangeWorkerFrame(t, ctx, replayWire, fleetRequest(joint.MethodWorkerComplete, fleetMarshal(t, late)))
	requireCode(t, res.Error, joint.CodeLeaseLost)
	if after, _, _ := a.snapshot(); len(after) != len(before) {
		t.Fatal("late terminal from the disconnected grant reached authority")
	}
	// Every other fact belongs to the new grant and the request is made on
	// its own session. A foreign-session or acquisition-token check cannot
	// mask the stale-generation mutation.
	stale := joint.BindingFromContext(bindingContext(ctx, &lease))
	stale.Lease.Generation = running.lease.Run.Lease.Generation
	stale.Run.Lease.Generation = stale.Lease.Generation
	terminal := joint.WorkerCompleteParams{WorkerExecutionBinding: stale, LeaseToken: stale.Lease.Token}
	before, _, _ = a.snapshot()
	res = exchangeWorkerFrame(t, ctx, wire, fleetRequest(joint.MethodWorkerComplete, fleetMarshal(t, terminal)))
	requireCode(t, res.Error, joint.CodeLeaseLost)
	after, held, drains := a.snapshot()
	if len(after) != len(before) || held.owner.Instance != newID || held.lease.LeaseGeneration != lease.Run.Lease.Generation || drains != 0 {
		t.Fatal("stale terminal report reached authority or modified the replacement grant")
	}
}
