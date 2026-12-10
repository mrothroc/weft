package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestWorkflowStateInvalidParamsAvoidStorage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, id, state string }{
		{name: "missing_identifier", state: "working"},
		{name: "missing_state", id: "opaque"},
		{name: "both_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A nil service makes any storage or failure-recording access fail the test.
			result, err := enterWorkflowState(context.Background(), nil, tc.id, "owner", "", tc.state)
			var wire *transport.ProtocolError
			if result != nil || !errors.As(err, &wire) || wire.Code != "INVALID_PARAMS" {
				t.Fatalf("invalid parameters must fail before storage: result=%s err=%v", result, err)
			}
			decoded := daemonproto.DecodeProgressReportError(context.Background(), err)
			var report *executor.ProgressReportError
			if !errors.As(decoded, &report) || report.Outcome != executor.ProgressReportUnavailable || !errors.Is(decoded, err) {
				t.Fatalf("invalid parameters must fail closed as unavailable: %v", decoded)
			}
		})
	}
}

func TestWorkflowStateRequiresExplicitFrom(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"lease_token":"opaque","id":"opaque","state":"working"}`, `{"lease_token":"opaque","id":"opaque","state":"working","from":null}`} {
		for _, lifecycle := range []bool{false, true} {
			t.Run(raw+map[bool]string{false: "/worker", true: "/lifecycle"}[lifecycle], func(t *testing.T) {
				// Nil services prove validation occurs before any lifecycle or audit write.
				var err error
				if lifecycle {
					_, err = (&daemonLifecycleBackend{}).handleWorkflowState(context.Background(), json.RawMessage(raw))
				} else {
					_, err = (&daemonWorkerBackend{}).handleWorkflowState(context.Background(), json.RawMessage(raw))
				}
				var wire *transport.ProtocolError
				if !errors.As(err, &wire) || wire.Code != "INVALID_PARAMS" {
					t.Fatalf("absent/null from admitted: %v", err)
				}
			})
		}
	}
	for _, raw := range []string{`{"lease_token":"opaque","state":"working","from":""}`, `{"lease_token":"opaque","state":"working","from":"before"}`} {
		var p daemonproto.BoundWorkerWorkflowStateParams
		if err := decodeWorkflowStateParams(json.RawMessage(raw), &p); err != nil {
			t.Fatalf("explicit from refused: %v", err)
		}
	}
}
