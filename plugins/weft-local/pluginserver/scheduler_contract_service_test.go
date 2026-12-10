package pluginserver

import (
	"encoding/json"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSchedulerProducer_NativeContract(t *testing.T) {
	f := newRedispatchFixture(t)
	r := schedulerProjectionRegistry(t, f)
	raw, err := r.HandleRequest(t.Context(), "contract", "daemon", daemonproto.MethodSchedulerDispatchContract, json.RawMessage(`{"version":1}`))
	if err != nil {
		t.Fatalf("native producer contract absent: %v", err)
	}
	result, err := daemonproto.DecodeSchedulerDispatchContractResult(raw)
	if err != nil || !daemonproto.ValidSchedulerDispatchContract(result) {
		t.Fatalf("invalid complete producer contract: %+v %v", result, err)
	}
	lifecycle, err := f.store.SchedulerLifecycleContract(t.Context())
	if err != nil || result.ProviderNamespace != lifecycle.ProviderNamespace {
		t.Fatalf("contract namespace diverged: %+v %v", result, err)
	}
	if _, err = r.HandleRequest(t.Context(), "unknown-field", "daemon", daemonproto.MethodSchedulerDispatchContract, json.RawMessage(`{"version":1,"ignored":true}`)); err == nil {
		t.Fatal("contract silently ignored an unknown field")
	}
}
