package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestRunContractTypedProviderRefusalPassthrough(t *testing.T) {
	const (
		step   = "run_contract dedup namespace"
		class  = "auth"
		secret = "private-tenant-session-canary"
	)
	refusal := daemonproto.ErrorWithKind(daemonproto.CodeInternal, "run_contract unavailable: "+secret, "run_contract_unavailable")
	refusal.Details["step"] = step
	refusal.Details["cause_class"] = class
	client := NewProtocolEnqueuer(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != hostproto.MethodRunContract {
			t.Fatalf("unexpected provider method %q after run_contract refusal", method)
		}
		return nil, refusal
	}, nil)
	tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(), Enqueuer: client})
	_, err := tool.dispatchService().PrepareDispatch(t.Context(), dispatch.DispatchInput{
		Placement:    "pool",
		EnqueueInput: dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Target: "cloud"},
	}, dispatch.ConfigSnapshot{})
	if err == nil {
		t.Fatal("pool dispatch succeeded despite typed provider run_contract refusal")
	}
	msg := err.Error()
	for _, want := range []string{client.ProviderName(), step, class} {
		if !strings.Contains(msg, want) {
			t.Errorf("typed refusal error %q does not name %q", msg, want)
		}
	}
	for _, forbid := range []string{"requires provider_lifecycle_receipts_required", "upgrade/restart", secret} {
		if strings.Contains(msg, forbid) {
			t.Errorf("typed refusal error %q contains forbidden %q", msg, forbid)
		}
	}
}

func TestRunContractCapabilityRefusalControl(t *testing.T) {
	for _, tc := range []struct {
		name string
		enq  *ProtocolEnqueuer
	}{
		{
			name: "method_not_supported",
			enq: NewProtocolEnqueuer(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				if method != hostproto.MethodRunContract {
					t.Fatalf("unexpected method %q", method)
				}
				return nil, daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "private-provider-diagnostic", daemonproto.ErrorKindLifecycleRequired)
			}, nil),
		},
		{
			name: "no_daemon_component",
			enq:  NewProtocolEnqueuer(nil, nil),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.enq.ValidateRunContract(t.Context())
			if err == nil {
				t.Fatal("missing run_contract capability was accepted")
			}
			msg := err.Error()
			if !strings.Contains(msg, "requires provider_lifecycle_receipts_required (run_contract)") || !strings.Contains(msg, "upgrade/restart before retrying") {
				t.Fatalf("control error = %q, want capability-required message", msg)
			}
			if strings.Contains(msg, "private-provider-diagnostic") {
				t.Fatalf("control error leaked private provider text: %q", msg)
			}
		})
	}
}

func TestRunContractUntypedProviderErrorStaysClosed(t *testing.T) {
	const marker = "private-provider-canary-X9"
	for _, cause := range []error{
		errors.New(marker),
		&transport.ProtocolError{Code: transport.ProtocolCodeInternal, Message: marker, Details: map[string]any{"error_kind": "unknown_provider_failure"}},
		func() error {
			pe := daemonproto.ErrorWithKind(daemonproto.CodeInternal, marker, "run_contract_unavailable")
			pe.Details["step"] = marker
			pe.Details["cause_class"] = marker
			return pe
		}(),
	} {
		client := NewProtocolEnqueuer(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return nil, cause
		}, nil)
		err := client.ValidateRunContract(t.Context())
		if err == nil {
			t.Fatal("untyped provider error was accepted")
		}
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("untyped provider error leaked raw text: %q", err.Error())
		}
		if !strings.Contains(err.Error(), "requires provider_lifecycle_receipts_required (run_contract)") {
			t.Fatalf("untyped provider error did not fail closed with capability message: %q", err.Error())
		}
	}
}

func TestPoolDispatchLifecycleContractCensusMismatch(t *testing.T) {
	const (
		reason = "census_service_set_stale"
		secret = "private-provider-diagnostic-census-canary"
	)
	refusals := []struct {
		name string
		err  error
	}{
		{
			name: "typed_attestation_refusal",
			err: func() error {
				pe := daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", secret, "dispatch_lifecycle_attestation_refused")
				pe.Details["step"] = daemonproto.MethodDispatchLifecycleContract
				pe.Details["reason"] = reason
				return pe
			}(),
		},
		{
			name: "lifecycle_required_with_reason",
			err: func() error {
				pe := daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", secret, daemonproto.ErrorKindLifecycleRequired)
				pe.Details["reason"] = reason
				return pe
			}(),
		},
		{
			name: "dispatch_lifecycle_not_enabled_message",
			err:  daemonproto.ErrorWithKind("METHOD_NOT_SUPPORTED", "dispatch lifecycle not enabled: "+reason, daemonproto.ErrorKindLifecycleRequired),
		},
		{
			name: "cause_class_carries_admission_reason",
			err: func() error {
				pe := daemonproto.ErrorWithKind(daemonproto.CodeInternal, secret, "dispatch_lifecycle_unavailable")
				pe.Details["step"] = daemonproto.MethodDispatchLifecycleContract
				pe.Details["cause_class"] = reason
				return pe
			}(),
		},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			client := NewProtocolEnqueuer(func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
				switch method {
				case hostproto.MethodRunContract:
					return json.Marshal(hostproto.RunContractResult{
						Version: 1, PoolAdmission: true, RunBinding: true,
						PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: "namespace",
					})
				case daemonproto.MethodDispatchLifecycleContract:
					return nil, tc.err
				default:
					t.Fatalf("unexpected method %q", method)
					return nil, nil
				}
			}, nil)
			tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ProjectRoot: t.TempDir(), Enqueuer: client})
			_, err := tool.dispatchService().PrepareDispatch(t.Context(), dispatch.DispatchInput{
				Placement:    "pool",
				EnqueueInput: dispatch.EnqueueInput{TaskID: "task", Executor: "engine", Target: "cloud"},
			}, dispatch.ConfigSnapshot{})
			if err == nil {
				t.Fatal("pool dispatch succeeded despite provider census mismatch refusal")
			}
			msg := err.Error()
			if !strings.Contains(msg, reason) {
				t.Errorf("census mismatch error %q does not name provider reason %q", msg, reason)
			}
			for _, forbid := range []string{"requires provider_lifecycle_receipts_required", "upgrade/restart", secret} {
				if strings.Contains(msg, forbid) {
					t.Errorf("census mismatch error %q contains forbidden %q", msg, forbid)
				}
			}
		})
	}
}
