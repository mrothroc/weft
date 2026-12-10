package mcp

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestProtocolEnqueueSeparatesNamedAndInventoryMetadata(t *testing.T) {
	for _, name := range []string{"pi", "alias", ""} {
		t.Run("engine-"+name, func(t *testing.T) {
			f := &fakeInvoke{result: json.RawMessage(`{"run_contract_version":1,"admission_key":"key","run_admission":{"run_id":"run","dispatched_at":"2026-10-01T00:00:00Z","placement":"pool"},"status":"accepted"}`)}
			var selected []string
			e := NewProtocolEnqueuer(f.invoke, func() []string { selected = []string{"declared", "pi", "alias"}; return selected })
			// Keep the behavioral regression executable against the prior constructor.
			if configurable, ok := any(e).(interface {
				WithExecutorInventory(func() []string) *ProtocolEnqueuer
			}); ok {
				configurable.WithExecutorInventory(func() []string { selected = []string{"declared"}; return selected })
			}
			req := EnqueueRequest{TaskID: "item", RequiredEngine: name, Contract: coreproto.EnqueueContract{ExecutionTimeout: "30m"}, AdmissionKey: "key", Run: executor.RunAdmission{RunID: "run", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Placement: "pool"}}
			err := e.SubmitTask(t.Context(), req)
			if name == "" {
				// The existing wire contract requires a nonempty engine. Projection
				// precedes validation; omission must not invoke a provider or resolve names.
				if err == nil || f.gotMethod != "" {
					t.Fatalf("empty engine crossed protocol admission: %v", err)
				}
				if !slices.Equal(selected, []string{"declared"}) {
					t.Fatalf("omission selected names %v, want declared inventory", selected)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var params daemonproto.EnqueueParams
			if err := json.Unmarshal(f.gotParams, &params); err != nil {
				t.Fatal(err)
			}
			want := []string{"declared", "pi", "alias"}
			if !slices.Equal(params.AvailableExecutors, want) {
				t.Fatalf("name=%q forwarded %v, want %v", name, params.AvailableExecutors, want)
			}
		})
	}
}
