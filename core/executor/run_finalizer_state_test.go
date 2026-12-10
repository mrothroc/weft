package executor

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestFinalizerRunStatePreparationOrder(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "acknowledged"
		if fail {
			name = "uncertain"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			var order []string
			expected := errors.New("state receipt unconfirmed")
			source := &MockTaskSource{CompleteFn: func(context.Context, string, RunResult) error { order = append(order, "report"); return nil }}
			admission := terminalAdmissionFunc(func(ctx context.Context, _ PreparedOutcome, _ time.Time) (TerminalDelivery, error) {
				order = append(order, "admission")
				return &finalizerTestDelivery{ctx: ctx, publish: func(error) {}}, nil
			})
			f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: TaskLease{TaskID: "fixture", LeaseToken: "token"}, Source: source, Admission: admission})
			f.SetOutputStop(func() { order = append(order, "stop") })
			if err := f.SetStatePreparation(func(ctx context.Context, _ Finalization) error {
				order = append(order, "state")
				if _, ok := ctx.Deadline(); !ok {
					t.Error("unbounded preparation")
				}
				if fail {
					return &RunStateRecoveryError{Err: expected}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			request := Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}}
			ctx, err := f.Prepare(t.Context(), request)
			if fail {
				if !errors.Is(err, expected) || !reflect.DeepEqual(order, []string{"stop", "state"}) {
					t.Fatalf("reported after uncertain state: %v %v", order, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.Prepare(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			if err = f.Finalize(ctx, request); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(order, []string{"stop", "state", "admission", "report"}) {
				t.Fatalf("preparation order: %v", order)
			}
		})
	}
}
