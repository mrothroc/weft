//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/procidentity"
)

func TestProcessLaunchGapRetainsRecoveryHold(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	observer := f.store.NewProcessObserver(g)
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	if err := observer.BeforeStart(ctx, "fixture-nonce"); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "fixture-nonce", Joined: true, Reason: "unknown launch gap"}); err != nil {
		t.Fatal(err)
	}
	var phase string
	if err := f.db.QueryRow("SELECT phase FROM adhoc_execution_drains WHERE execution_id='fixture-nonce'").Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != "unknown" {
		t.Fatal("unknown launch lost hold")
	}
	if err := f.store.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Acquire(ctx, f.request); err == nil {
		t.Fatal("unknown process allowed regrant")
	}
}

func TestOwnedProcessDrainReceiptIndependentReader(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	got := execproc.Run(f.store.ProcessContext(ctx, g), execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 0.05"}, WaitDelay: time.Second})
	if got.Class != execproc.Success {
		t.Fatalf("owned process failed: %v", got.Err)
	}
	var phase string
	var raw []byte
	if err := f.db.QueryRow("SELECT phase,drain_receipt FROM adhoc_execution_drains WHERE lease_token=?", g.Run.Lease.Token).Scan(&phase, &raw); err != nil {
		t.Fatal(err)
	}
	var proof execproc.ProcessEvidence
	if err := json.Unmarshal(raw, &proof); err != nil {
		t.Fatal(err)
	}
	if phase != "drained" || !proof.Joined || !proof.DrainKnown || proof.Leader.Birth == "" || proof.Nonce == "" {
		t.Fatalf("durable drain proof missing: %s %s", phase, raw)
	}
}

func TestHostObservedProcessJoinsOwnedTree(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	ctx, cancel := context.WithCancel(executor.WithLeaseBinding(t.Context(), g.Binding()))
	defer cancel()
	result := make(chan execproc.Result, 1)
	go func() {
		result <- execproc.Run(f.store.ProcessContext(ctx, g), execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 30 & wait"}, WaitDelay: time.Second})
	}()
	joined := false
	defer func() {
		cancel()
		if !joined {
			select {
			case <-result:
			case <-time.After(5 * time.Second):
				t.Error("engine did not join")
			}
		}
	}()
	probe := procidentity.ExecutionProbe{}
	var leader execproc.ProcessIdentity
	deadline := time.Now().Add(5 * time.Second)
	for {
		var raw []byte
		err := f.db.QueryRow("SELECT owned_processes FROM adhoc_execution_drains WHERE lease_token=? AND phase='running'", g.Run.Lease.Token).Scan(&raw)
		if err == nil {
			var owned []execproc.ProcessIdentity
			if err := json.Unmarshal(raw, &owned); err != nil {
				t.Fatal(err)
			}
			if len(owned) > 0 {
				leader = owned[0]
			}
		}
		census, err := probe.Census(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		live := 0
		for _, p := range census {
			if leader.PID > 0 && p.Group == leader.Group && !p.Zombie {
				live++
			}
		}
		if live >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing real parent/child positive control")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	got := <-result
	joined = true
	if got.Class != execproc.Cancelled {
		t.Fatalf("cancel=%v %v", got.Class, got.Err)
	}
	census, err := probe.Census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range census {
		if p.Group == leader.Group && !p.Zombie {
			t.Fatal("real host census sees surviving engine child")
		}
	}
	var phase string
	if err := f.db.QueryRow("SELECT phase FROM adhoc_execution_drains WHERE lease_token=?", g.Run.Lease.Token).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != "drained" {
		t.Fatalf("owned tree not durably drained: %s", phase)
	}
}
