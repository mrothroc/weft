package adhoclease_test

import (
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestSettleUnissuedTaskBindingClosesAndInvalidatesRecoveryDigest(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "task-ref"
	g := f.grant(t)
	b, err := f.store.RequestTaskBinding(t.Context(), g, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.CloseTaskIntent(t.Context(), g, b); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	retained, err := f.store.RetainedBinding(t.Context(), g.SourceRoot, b.ID)
	if err != nil || retained == nil || retained.Phase != "close_pending" {
		t.Fatalf("fixture did not retain close_pending binding: row=%+v err=%v", retained, err)
	}
	settlement, err := f.store.SettleUnissuedTaskBinding(t.Context(), g, b)
	if err != nil || settlement == nil {
		t.Fatalf("settle unissued binding: settlement=%+v err=%v", settlement, err)
	}
	if settlement.Settlement != "never-reserved" || settlement.Receipt.OperationID == "" || settlement.Receipt.Kind != "binding_settlement" {
		t.Fatalf("invalid settlement receipt: %+v", settlement)
	}
	if row, err := f.store.RetainedBinding(t.Context(), g.SourceRoot, b.ID); err != nil || row != nil {
		t.Fatalf("settled binding still retained: row=%+v err=%v", row, err)
	}
	if again, err := f.store.SettleUnissuedTaskBinding(t.Context(), g, b); err != nil || again != nil {
		t.Fatalf("settlement not idempotent: again=%+v err=%v", again, err)
	}
	attachment, err := adhoclease.OpenEffectAttachment(t.Context(), f.config.Path, f.config.Layout, f.config.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attachment.Close() }()
	_, _, err = attachment.BeginBindingRecovery(t.Context(), adhoclease.BindingRecoveryRequest{
		BindingID: b.ID, Source: g.SourceRoot, ExpectedRecord: retained.Digest, Reason: "fixture recovery",
	})
	if !errors.Is(err, adhoclease.ErrBindingRecoveryConflict) {
		t.Fatalf("pre-settlement digest was not invalidated: %v", err)
	}
}
