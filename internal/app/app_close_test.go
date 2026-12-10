package app

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestCloseMaintenanceErrors(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("host maintenance cohorts require native process identity")
	}

	finishErr := errors.New("maintenance finish failed")
	for _, tc := range []struct {
		name         string
		cancelIntake bool
		finishErr    error
	}{
		{name: "intake_failure", cancelIntake: true},
		{name: "intake_and_finish_failure", cancelIntake: true, finishErr: finishErr},
		{name: "success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			ctx, finish, err := maintenance.StartHost(t.Context(), root, "test", runtimepath.Inputs{
				RuntimeDir: filepath.Join(root, "runtime"),
			})
			if err != nil {
				t.Fatalf("StartHost: %v", err)
			}
			t.Cleanup(func() {
				if err := finish(); err != nil {
					t.Errorf("finish host cohort: %v", err)
				}
			})

			// Cancel intake after enrollment. The real finish uses its own live context.
			intakeCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.cancelIntake {
				cancel()
			}
			a := &App{
				maintenanceContext: intakeCtx,
				maintenanceFinish: func() error {
					return errors.Join(finish(), tc.finishErr)
				},
			}

			err = a.Close()
			if tc.cancelIntake && !errors.Is(err, context.Canceled) {
				t.Errorf("Close() = %v, want intake error %v", err, context.Canceled)
			}
			if tc.finishErr != nil && !errors.Is(err, tc.finishErr) {
				t.Errorf("Close() = %v, want finish error %v", err, tc.finishErr)
			}
			if !tc.cancelIntake && tc.finishErr == nil && err != nil {
				t.Errorf("Close() = %v, want nil", err)
			}
		})
	}
}
