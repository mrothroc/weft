package mcp

import (
	"context"
	"encoding/json"
	"testing"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestProtocolPoolExecutionCapabilityNegotiation(t *testing.T) {
	for _, support := range []bool{true, false} {
		calls := 0
		e := NewProtocolEnqueuer(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
			calls++
			if method != daemonproto.MethodRunContract {
				t.Fatalf("unexpected capability effect: %s", method)
			}
			if support {
				return json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"execution_settings_version":1,"run_state_version":1}`), nil
			}
			return json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true}`), nil
		}, nil)
		err := dispatch.ValidatePoolExecution(t.Context(), e, dispatch.EnqueueRequest{Contract: coreproto.EnqueueContract{ExecutionSettingsVersion: 1}})
		if (err == nil) != support || calls != 1 {
			t.Fatalf("pool support=%t not negotiated: calls=%d err=%v", support, calls, err)
		}
	}
}
