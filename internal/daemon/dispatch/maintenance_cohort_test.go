package dispatch

import (
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0DispatchPrepareAndSubmitRefuseBeforeEffects(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	maintenancetest.PublishIntent(t, root)
	service := NewService(Deps{ProjectRoot: root})
	_, err := service.PrepareDispatch(t.Context(), DispatchInput{}, ConfigSnapshot{})
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) || refusal.Session != "plan" {
		t.Fatalf("prepare bypassed intent: %v", err)
	}
	prepared := &PreparedDispatch{service: service}
	_, err = prepared.Submit(t.Context())
	if !errors.As(err, &refusal) || refusal.Session != "plan" {
		t.Fatalf("submit bypassed intent: %v", err)
	}
}
