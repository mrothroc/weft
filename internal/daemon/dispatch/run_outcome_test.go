//go:build darwin || linux

package dispatch_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestRunOutcomeDirectSubmitAndReplay(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root, _, _, adhoc, deps := adhoctest.New(t, false)
	layout, err := adhoc.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	adhoc.WrapRunOnce = func(dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			calls++
			return worker.RunObservation{RunID: in.Lease.Run.RunID, Attempt: in.Lease.Run.Attempt}, context.Canceled
		}
	}
	s := dispatch.NewService(deps)
	input := adhoctest.Input()
	input.AdmissionKey = "direct"
	out, err := s.Dispatch(t.Context(), input)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("dispatch returned %v", err)
	}
	read := func() {
		t.Helper()
		v, err := dispatch.ReadRunOutcome(layout, root, root, out.RunID, func(*os.File) (bool, error) {
			t.Fatal("terminal lookup tried to acquire a lock")
			return false, nil
		})
		if err != nil || v == nil || v.Outcome != "interrupted" || v.Code != 130 {
			t.Fatalf("terminal = %+v, %v", v, err)
		}
	}
	read()
	input.Foreground = true
	if _, err = s.Dispatch(t.Context(), input); !errors.Is(err, dispatch.ErrDispatchReplay) || calls != 1 {
		t.Fatalf("redelivery: %v, execution count %d", err, calls)
	}
	read()
}

func TestRunOutcomeRegistrationFailsBeforeExecution(t *testing.T) {
	runtime := runtimeenv.SetRuntimeRoot(t)
	_, engine, _, _, deps := adhoctest.New(t, false)
	foreign := t.TempDir()
	if err := os.Symlink(foreign, filepath.Join(runtime, "run-outcomes")); err != nil {
		t.Fatal(err)
	}
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	if err == nil || out.RunID == "" || len(engine.Roots()) != 0 || out.Observation != nil {
		t.Fatalf("unsafe registration: %v, %+v", err, out)
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected files %v, %v", entries, err)
	}
}
