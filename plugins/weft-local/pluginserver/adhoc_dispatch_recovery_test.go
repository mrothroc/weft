//go:build unix

package pluginserver

import (
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/taskcoord"
)

func TestAdhocTaskBackedCrashRecoveryNoEngineReplay(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"reserve", "activate", "complete", "release"} {
		t.Run(point, func(t *testing.T) { testAdhocTaskBackedDispatch(t, false, point) })
	}
}
func verifyAdhocDispatchCrashRecovery(t *testing.T, f *coordFixture, engine *adhocPolicyEngine, p *daemonproto.AdhocEffectParams, out dispatch.DispatchOutcome, runErr error) {
	t.Helper()
	if runErr == nil || p == nil {
		t.Fatalf("crash boundary was not reached: %v", runErr)
	}
	expected := 0
	if p.Operation.Kind == "complete" || p.Operation.Kind == "release" {
		expected = 1
	}
	if engine.calls != expected {
		t.Fatalf("wrong pre-recovery execution count: %d want %d", engine.calls, expected)
	}
	layout, err := f.runtimeInputs(t).Layout()
	if err != nil {
		t.Fatal(err)
	}
	// A fresh production opener proves recovery depends on committed identity and
	// exact receipts, rather than the original adapter's in-memory state.
	authorityConfig, err := admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")).AdhocConfig(t.Context(), layout, f.runtimeInputs(t))
	if err != nil {
		t.Fatal(err)
	}
	host, err := adhoclease.Open(t.Context(), authorityConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Close() }()
	grant, binding, err := host.RecoverTaskEffect(t.Context(), *p)
	if err != nil {
		t.Fatal(err)
	}
	adapter := &taskcoord.Adapter{Authority: host, Grant: grant, Binding: binding, Bootstrap: f.adapter.Bootstrap, Call: f.adapter.Call}
	before := f.count(t, "adhoc_effect_consumptions")
	for i := 0; i < 2; i++ {
		if _, err := adapter.Inspect(t.Context(), *p); err != nil {
			t.Fatalf("exact receipt recovery: %v", err)
		}
	}
	if f.count(t, "adhoc_effect_consumptions") != before || engine.calls != expected {
		t.Fatal("receipt recovery re-executed engine or physical operation")
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		if err := adapter.UnlockTask(t.Context(), f.task, binding.ActorID); err != nil {
			t.Fatal(err)
		}
		if err := host.Fence(t.Context(), grant); err != nil {
			t.Fatal(err)
		}
		release, err := adapter.Request("release", struct{}{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := adapter.Execute(t.Context(), release); err != nil {
			t.Fatal(err)
		}
	}
	if f.count(t, "adhoc_task_guards") != 0 {
		t.Fatal("receipt/drain recovery left policy guard")
	}
	if engine.calls != expected {
		t.Fatal("recovery re-ran engine")
	}
	if out.RunID != grant.Run.RunID {
		t.Fatal("recovery adopted another run")
	}
}
