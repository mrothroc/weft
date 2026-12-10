package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/redaction"
)

func TestRenewalLossEncodingRetainsInternalCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("private driver bearer detail")
	loss := executor.LeaseLoss{ExecutionID: "execution", TaskID: "subject", Lease: executor.LeaseRef{Token: "bearer", Generation: "1"}, Reason: executor.LeaseLossRenewalUnavailable}
	err := encodeRenewalLoss("lease_loss", &executor.LeaseLostError{Loss: loss, Err: cause})
	if !errors.Is(err, cause) {
		t.Fatal("renewal loss encoding discarded the internal storage cause")
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Code != coreproto.CodeLeaseLost {
		t.Fatalf("wire contract changed: %v", err)
	}
	if strings.Contains(err.Error(), "bearer") {
		t.Fatal("public renewal error exposed private cause or bearer")
	}
	ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{ExecutionID: loss.ExecutionID, TaskID: loss.TaskID, Lease: loss.Lease})
	if decoded := coreproto.DecodeLeaseLossError(ctx, err); !errors.Is(decoded, cause) {
		t.Fatal("in-process decoding discarded internal cause")
	}
}

func TestRenewalWrappedLossStdioEnvelope(t *testing.T) {
	t.Parallel()
	cause := errors.New("private driver detail")
	registry := NewRegistry()
	registry.Register(daemonproto.ComponentDaemon, coreproto.MethodWorkerRenew, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return nil, encodeRenewalLoss("lease_loss", &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: "execution", TaskID: "subject", Lease: executor.LeaseRef{Token: "grant", Generation: "1"}, Reason: executor.LeaseLossRenewalUnavailable}, Err: cause})
	})
	server := NewServer("fixture", "test", []string{daemonproto.ComponentDaemon}, registry)
	var output bytes.Buffer
	request := transport.Request{Type: transport.TypeRequest, RequestID: "renew", Component: daemonproto.ComponentDaemon, Method: coreproto.MethodWorkerRenew}
	if err := transport.NewWriter(&output).WriteFrame(server.dispatchRequest(t.Context(), request)); err != nil {
		t.Fatal(err)
	}
	frame, err := transport.NewReader(&output).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil || response.Error.Code != coreproto.CodeLeaseLost || response.Error.Details["reason"] != string(executor.LeaseLossRenewalUnavailable) {
		t.Fatalf("wrapped loss changed stdio envelope: %s", frame)
	}
	if bytes.Contains(frame, []byte("private driver detail")) {
		t.Fatal("stdio exposed internal storage cause")
	}
}

func TestRenewalGenericFailureRetainsInternalCause(t *testing.T) {
	t.Parallel()
	cause := errors.New("private driver bearer detail")
	err := encodeRenewalLoss("mutation", cause)
	if !errors.Is(err, cause) {
		t.Fatal("generic renewal encoding discarded internal cause")
	}
	var wire *transport.ProtocolError
	if !errors.As(err, &wire) || wire.Code != "INTERNAL" {
		t.Fatalf("generic failure changed wire code: %v", err)
	}
	if strings.Contains(err.Error(), "bearer") {
		t.Fatal("generic renewal error exposed private cause")
	}
}

func TestRenewalProviderFailureDiagnostics(t *testing.T) {
	const secret = "renewal-provider-private-credential"
	const bearer = "unregistered-bearer-credential"
	t.Setenv("WEFT_WORKER_CREDENTIAL", secret)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	cause := fmt.Errorf("injected provider failure: %s; Authorization: Bearer %s", secret, bearer)
	registry := NewRegistry()
	registry.Register(daemonproto.ComponentDaemon, coreproto.MethodWorkerRenew, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		err := encodeRenewalLoss("mutation", cause)
		if !errors.Is(err, cause) {
			t.Error("fallback discarded the private provider cause")
		}
		return nil, err
	})
	server := NewServer("fixture", "test", []string{daemonproto.ComponentDaemon}, registry)
	request := transport.Request{Type: transport.TypeRequest, RequestID: "renew-provider", Component: daemonproto.ComponentDaemon, Method: coreproto.MethodWorkerRenew}
	var output bytes.Buffer
	if err := transport.NewWriter(&output).WriteFrame(server.dispatchRequest(t.Context(), request)); err != nil {
		t.Fatal(err)
	}
	frame, err := transport.NewReader(&output).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err := json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil || response.Error.Code != "INTERNAL" || response.Error.Message != "cannot confirm lease renewal" {
		t.Fatalf("fallback changed the public envelope: %s", frame)
	}
	var record map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
		t.Fatalf("decode provider warning: %v", err)
	}
	if record["msg"] != "worker lease provider unavailable" || record["phase"] != "renewal_provider" || record["level"] != "WARN" {
		t.Fatalf("missing provider warning: %v", record)
	}
	for _, fields := range []map[string]any{record, response.Error.Details} {
		message, _ := fields["cause"].(string)
		if fields["cause_class"] != "*errors.errorString" || !strings.Contains(message, "injected provider failure") || !strings.Contains(message, redaction.Marker) {
			t.Errorf("missing redacted provider class/message: %v", fields)
		}
		if want := "injected provider failure: " + redaction.Marker + "; Authorization: " + redaction.Marker; message != want {
			t.Errorf("provider diagnostic must mask both credentials and preserve surrounding text: got %q want %q", message, want)
		}
	}
	for _, output := range [][]byte{logs.Bytes(), frame} {
		for _, forbidden := range []string{secret, bearer} {
			if bytes.Contains(output, []byte(forbidden)) {
				t.Error("provider diagnostic exposed a credential")
			}
		}
	}
}

type renewalNilProviderError struct{ message string }

func (e *renewalNilProviderError) Error() string { return e.message }

func TestRenewalProviderNilFailureDiagnostics(t *testing.T) {
	var typedNil *renewalNilProviderError
	for _, test := range []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"typed_nil", typedNil},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			err := encodeRenewalLoss("mutation", test.err)
			// Require the bare envelope so no nil provider cause can be retained.
			wire, ok := err.(*transport.ProtocolError)
			if !ok || wire == nil {
				t.Fatalf("nil provider must return a bare protocol error, got %T", err)
			}
			if wire.Code != "INTERNAL" || wire.Message != "cannot confirm lease renewal" || err.Error() != "INTERNAL: cannot confirm lease renewal" {
				t.Fatalf("nil provider changed the generic refusal: %v", err)
			}
			if wire.Details != nil {
				t.Errorf("nil provider must not have details: %v", wire.Details)
			}
			var record map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
				t.Fatalf("decode provider warning: %v", err)
			}
			if record["msg"] != "worker lease provider unavailable" || record["phase"] != "renewal_provider" || record["level"] != "WARN" {
				t.Fatalf("missing provider warning: %v", record)
			}
			if record["caller"] != "mutation" {
				t.Errorf("nil provider warning lost caller: %v", record)
			}
			for _, key := range []string{"cause", "cause_class"} {
				if _, present := record[key]; present {
					t.Errorf("nil provider warning must not have %s: %v", key, record)
				}
			}
		})
	}
}

func TestRenewalProviderFailureCallerDiagnostics(t *testing.T) {
	for _, test := range []struct {
		caller string
		phase  string
	}{
		{caller: "worker_decline"},
		{caller: "worker_hold_workspace_recovery"},
		{caller: "run_binding"},
		{caller: "mutation"},
		{caller: "lease_loss"},
		{caller: "renewal_attempt/authority_read", phase: "authority_read"},
		{caller: "renewal_attempt/task_owner_read", phase: "task_owner_read"},
		{caller: "renewal_attempt/renewal_update", phase: "renewal_update"},
		{caller: "renewal_attempt/renewal_rebind", phase: "renewal_rebind"},
	} {
		t.Run(test.caller, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			cause := errors.New("injected provider failure")
			var err error
			if test.phase != "" {
				err = encodeRenewalAttemptError(t.Context(), test.phase, cause)
			} else {
				err = encodeRenewalLoss(test.caller, cause)
			}
			var record map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &record); err != nil {
				t.Fatalf("decode provider warning: %v", err)
			}
			if record["msg"] != "worker lease provider unavailable" || record["phase"] != "renewal_provider" || record["level"] != "WARN" || record["caller"] != test.caller {
				t.Errorf("provider warning lost caller: %v", record)
			}
			var wire *transport.ProtocolError
			if !errors.As(err, &wire) || wire == nil || wire.Code != "INTERNAL" || wire.Message != "cannot confirm lease renewal" {
				t.Fatalf("caller label changed fallback envelope: %v", err)
			}
			if len(wire.Details) != 2 || wire.Details["cause_class"] != "*errors.errorString" || wire.Details["cause"] != "injected provider failure" {
				t.Errorf("caller label changed wire cause fields: %v", wire.Details)
			}
			if _, present := wire.Details["caller"]; present {
				t.Error("caller label must appear only in the warning")
			}
		})
	}
}
