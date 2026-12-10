package poolstore

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// A lost acquisition whose engine entered with unknown drain is a listed,
// releasable hold; a later proven drain settles it as proof and frees capacity.
func TestEnteredLossRecordsListedHoldUntilDrainProof(t *testing.T) {
	s, reg, ref, now := processFixture(t)
	ctx := t.Context()
	*now = now.Add(2 * time.Minute)
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatal(err)
	}
	hold := onlyProcessHold(t, s)
	if hold.Revision != 1 || hold.CapacityState != "held" || hold.MaterialState != "held" ||
		hold.RowKey != ref.Binding.Lease.Token || hold.Generation != 1 || hold.WorkerID != reg.WorkerID {
		t.Fatalf("loss hold = %+v", hold)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if again := onlyProcessHold(t, s); again.HoldID != hold.HoldID || again.Revision != 1 {
		t.Fatalf("replayed loss changed the hold: %+v", again)
	}
	enqueueRouted(t, s, "next", "local", "engine", 1)
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "blocked")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("loss hold freed capacity: %v", err)
	}
	proof := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, proof); err != nil {
		t.Fatal(err)
	}
	settled := onlyProcessHold(t, s)
	if settled.CapacityState != "proven_drained" || settled.MaterialState != "proven_drained" ||
		settled.Revision != 2 || settled.Release != nil || settled.Drain.State != "proven_drained" {
		t.Fatalf("proof did not settle the hold: %+v", settled)
	}
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "after-proof")); err != nil {
		t.Fatalf("proven drain did not free capacity: %v", err)
	}
}

func TestLossNoEngineLaunchProofRefusedAfterLaunch(t *testing.T) {
	s, _, ref, _ := processFixture(t)
	ctx := t.Context()
	p, _, _ := processLaunches(ref)
	recordLaunch(t, s, ref, p, nil, false)
	proof := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, proof); !errors.Is(err, ErrConflict) {
		t.Fatalf("contradicted no-launch loss proof = %v", err)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if hold := onlyProcessHold(t, s); hold.CapacityState != "held" {
		t.Fatalf("hold after refused proof = %+v", hold)
	}
}

// A proven drain deferred by an unresolved effect settles the hold when the
// identical loss report is retried after the effect settles.
func TestDeferredLossProofSettlesHoldOnRetry(t *testing.T) {
	s, reg, ref, _ := processFixture(t)
	ctx := t.Context()
	intent := OperationRequest{RowKey: ref.Binding.Lease.Token, Kind: "adoption", Key: "one", Execution: &ref}
	if _, err := s.BeginOperation(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if hold := onlyProcessHold(t, s); hold.CapacityState != "held" {
		t.Fatalf("unknown loss hold = %+v", hold)
	}
	proof := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, proof); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("proof before the effect settled = %v", err)
	}
	if hold := onlyProcessHold(t, s); hold.CapacityState != "held" {
		t.Fatalf("deferred proof settled the hold early: %+v", hold)
	}
	if _, err := s.SettleOperation(ctx, intent, OperationResult{State: OperationCancelled}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, proof); err != nil {
		t.Fatalf("retried proof = %v", err)
	}
	if hold := onlyProcessHold(t, s); hold.CapacityState != "proven_drained" || hold.MaterialState != "proven_drained" {
		t.Fatalf("retried proof left the hold stranded: %+v", hold)
	}
	enqueueRouted(t, s, "next", "local", "engine", 1)
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "after-retry")); err != nil {
		t.Fatalf("retried proof did not free capacity: %v", err)
	}
}
