//go:build unix

package dispatch_test

import (
	"context"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type dispatchSinkWitness struct {
	base                     executor.EventSink
	t                        *testing.T
	states, gates, terminals atomic.Int64
}

func (w *dispatchSinkWitness) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := w.base.Deliver(ctx, e)
	if err == nil {
		if validation := executor.ValidateEventReceipt(e, receipt); validation != nil {
			w.t.Error(validation)
		}
	}
	switch e.Kind {
	case "state_ack":
		w.states.Add(1)
	case "gate_evaluation":
		w.gates.Add(1)
	case "terminal_outcome":
		w.terminals.Add(1)
	}
	return receipt, err
}
func TestAdhocDispatchWrapSink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	root, engine, gates, a, deps := adhocFixture(t, true)
	field := reflect.ValueOf(a).Elem().FieldByName("WrapSink")
	if !field.IsValid() {
		t.Fatal("dispatch composition drops the run-once sink observer")
	}
	var witness *dispatchSinkWitness
	field.Set(reflect.ValueOf(func(base executor.EventSink) executor.EventSink {
		witness = &dispatchSinkWitness{base: base, t: t}
		return witness
	}))
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput())
	if err != nil {
		t.Fatal(err)
	}
	if witness == nil || witness.states.Load() != 3 || witness.gates.Load() != 2 || witness.terminals.Load() != 1 {
		t.Fatalf("observer did not see workflow reporting: %+v", witness)
	}
	if len(engine.roots) != 2 || len(gates.inputs) != 2 || out.Result == nil {
		t.Fatalf("observer bypassed real workflow: %+v", out)
	}
	if fixtureGit(t, root, "show", out.Result.RefName+":result.txt") != "fixture stage\nfixture stage" {
		t.Fatal("retained result lost")
	}
}
