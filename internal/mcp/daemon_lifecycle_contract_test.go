package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestLifecyclePreflightDiagnosticsAreSafe(t *testing.T) {
	const marker = "private-preflight-canary"
	client := NewProtocolEnqueuer(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"private-preflight-canary":true}`), nil
	}, nil)
	checks := []func() error{func() error { return client.ValidateRunContract(t.Context()) }, func() error { _, err := client.SubmissionDedupContract(t.Context()); return err }}
	for _, check := range checks {
		err := check()
		if err == nil {
			t.Fatal("malformed preflight was accepted")
		}
		if strings.Contains(fmt.Errorf("public wrapper: %w", err).Error(), marker) {
			t.Error("untrusted preflight field escaped error wrapping")
		}
	}
}

func TestProtocolLifecycleNegotiation(t *testing.T) {
	for _, failure := range []error{&transport.ProtocolError{Code: "METHOD_NOT_SUPPORTED", Message: "private-provider-diagnostic"}, &transport.ProtocolError{Code: "NOT_FOUND", Message: "private-provider-diagnostic"}, context.DeadlineExceeded, nil} {
		calls := []string{}
		invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			calls = append(calls, method)
			if plugin.ProgressFromContext(ctx) == nil {
				t.Error("preflight did not install safe progress before invoke")
			}
			if method == hostproto.MethodRunContract {
				return json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":"namespace"}`), nil
			}
			return json.RawMessage(`{}`), failure
		}
		e := NewProtocolEnqueuer(invoke, nil)
		negotiator, ok := any(e).(interface{ ValidateLifecycleContract(context.Context) error })
		if !ok {
			t.Fatal("protocol enqueuer lacks mandatory lifecycle negotiation")
		}
		err := negotiator.ValidateLifecycleContract(t.Context())
		var reason interface{ Reason() string }
		if !errors.As(err, &reason) || reason.Reason() != "provider_lifecycle_receipts_required" || len(calls) != 2 {
			t.Fatal("old or malformed provider did not refuse negotiated lifecycle")
		}
		if strings.Contains(err.Error(), "private-provider-diagnostic") {
			t.Fatal("untrusted preflight diagnostic escaped")
		}
		if failure != nil && !errors.Is(err, failure) {
			t.Fatal("safe refusal lost internal cause identity")
		}
	}
}

func TestProtocolLifecycleNegotiationNamespaceAndRoster(t *testing.T) {
	for _, variant := range []string{"valid", "namespace", "missing-method", "duplicate-method", "version"} {
		client := NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			if method == hostproto.MethodRunContract {
				return json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: "namespace"})
			}
			if method != daemonproto.MethodDispatchLifecycleContract {
				t.Fatal("unexpected capability probe")
			}
			if _, err := daemonproto.DecodeDispatchLifecycleContractParams(raw); err != nil {
				t.Fatal(err)
			}
			r := struct {
				daemonproto.DispatchLifecycleContractResult
				Modes []string `json:"guarded_dispatch_modes"`
			}{daemonproto.DispatchLifecycleContractResult{Version: 2, Contract: daemonproto.DispatchLifecycleContract, ProviderNamespace: "namespace", Acceptance: "atomic-enqueue-v1", SessionOwnership: "exclusive-reservation-v1", Retention: "authority-lifetime", Methods: daemonproto.DispatchLifecycleMethods()}, []string{daemonproto.DispatchModePoll}}
			switch variant {
			case "namespace":
				r.ProviderNamespace = "other"
			case "missing-method":
				r.Methods = r.Methods[:4]
			case "duplicate-method":
				r.Methods[4] = r.Methods[0]
			case "version":
				r.Version = 3
			}
			return json.Marshal(r)
		}, nil)
		if err := client.ValidateLifecycleContract(t.Context()); (err != nil) != (variant != "valid") {
			t.Fatalf("capability verdict disagreed for %s", variant)
		}
	}
}
