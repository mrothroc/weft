package executor

import (
	"context"
	"testing"
)

func TestSharedCheckpointHelpersRefuseCapturedLoss(t *testing.T) {
	ctx := WithLeaseLossGuard(context.Background(), capturedLossGuard{&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}})
	store := newMockCheckpointStore()
	cp := BuildGateCheckpoint(GateCheckpointParams{TaskID: "task", LeaseToken: "token"})
	saved := SaveCheckpointMetered(ctx, store, cp)
	deleted := DeleteCheckpointMetered(ctx, store, cp.TaskID)
	if saved || deleted || store.saveCount != 0 || store.deleteCount != 0 {
		t.Fatalf("shared checkpoint helper wrote after loss: saves=%d deletes=%d", store.saveCount, store.deleteCount)
	}
	if !SaveCheckpointMetered(context.Background(), store, cp) || !DeleteCheckpointMetered(context.Background(), store, cp.TaskID) {
		t.Fatal("healthy checkpoint control refused")
	}
}
