package dispatch_test

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestPreparationEffectRetainsAcknowledgementGrace(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	cleanup, stop := dispatch.DetachedCleanupContext(t.Context())
	until, _ := cleanup.Deadline()
	grace := time.Until(until)
	stop()
	ctx, cancel := context.WithTimeout(t.Context(), 3*grace)
	defer cancel()
	deps, probe := newRedispatchFixture(t)
	provider := probe.receiptProviderFor(probe)
	previous := provider.Hooks.Apply
	provider.Hooks.Apply = func(effectCtx context.Context, params daemonproto.DispatchLifecycleApplyParams) error {
		want, _ := ctx.Deadline()
		got, ok := effectCtx.Deadline()
		// Exact reconciliation state machine: a normal guarded effect retains the original preparation deadline.
		if !ok || !got.Equal(want) {
			t.Errorf("normal effect lost preparation deadline: got %s want %s", got, want)
		}
		timer := time.NewTimer(grace + 100*time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-effectCtx.Done():
			return effectCtx.Err()
		}
		return previous(effectCtx, params)
	}
	service := dispatch.NewService(deps)
	p, err := service.PrepareRedispatch(ctx, dispatch.RedispatchInput{TaskID: "task", Model: "model"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	out, err := p.Submit(ctx)
	// Exact reconciliation state machine: a completed slow Apply is acknowledged from the durable provider receipt.
	if err != nil {
		t.Fatalf("successful normal effect consumed its acknowledgement grace: %v", err)
	}
	view, err := deps.AdmissionJournal.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	// Exact reconciliation state machine: host acknowledgment must match the retained provider reopen receipt.
	if err != nil || view.Submission.Effects["reopen"].State != "ack" || view.Submission.Effects["reopen"].Origin != "provider_receipt_v1" {
		t.Fatalf("normal effect acknowledgement not durable: %+v %v", view.Submission, err)
	}
}
