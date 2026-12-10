package daemonproto_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func workflowStartErrorRoundTrip(t *testing.T, input error, code, kind string) {
	t.Helper()
	wire := daemonproto.EncodeWorkflowStartStateError(input)
	var pe *transport.ProtocolError
	if !errors.As(wire, &pe) || pe.Code != code || pe.Details["error_kind"] != kind || len(pe.Details) != 1 {
		t.Fatalf("incorrect public encoding: %v", wire)
	}
	raw, err := json.Marshal(transport.Response{Error: pe})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private credential marker") {
		t.Fatal("encoder exposed private cause")
	}
	var response transport.Response
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	_, cause := daemonproto.DecodeDaemonResponse(daemonproto.MethodWorkflowStartState, &response)
	wrapped := fmt.Errorf("route: %w", cause)
	decoded := daemonproto.DecodeWorkflowStartStateError(wrapped)
	if reflect.TypeOf(decoded) != reflect.TypeOf(input) || !errors.Is(decoded, wrapped) || !strings.Contains(decoded.Error(), "public diagnostic") {
		t.Fatalf("round trip lost type, diagnostic or cause: %T %v", decoded, decoded)
	}
	if daemonproto.DecodeWorkflowStartStateError(decoded) != decoded {
		t.Fatal("decoder is not idempotent")
	}
}

func TestWorkflowStartStateUnavailableRoundTrip(t *testing.T) {
	workflowStartErrorRoundTrip(t, &daemonproto.WorkflowStartUnavailableError{Message: "public diagnostic", Err: &transport.ProtocolError{Code: "PRIVATE", Message: "private credential marker"}}, "WORKFLOW_START_UNAVAILABLE", "workflow_start_unavailable")
}

func TestWorkflowStartStateTaskNotFoundRoundTrip(t *testing.T) {
	workflowStartErrorRoundTrip(t, &daemonproto.WorkflowStartTaskNotFoundError{Message: "public diagnostic", Err: errors.New("private credential marker")}, "NOT_FOUND", "workflow_start_task_not_found")
}

func TestWorkflowStartStateErrorUnknownPassthrough(t *testing.T) {
	var nilProtocol *transport.ProtocolError
	var nilUnavailable *daemonproto.WorkflowStartUnavailableError
	var nilNotFound *daemonproto.WorkflowStartTaskNotFoundError
	for _, err := range []error{
		nil, nilProtocol, nilUnavailable, nilNotFound, errors.New("unknown detail"),
		daemonproto.Error("NOT_FOUND", "legacy"), daemonproto.Error("INTERNAL", "unknown"),
		daemonproto.ErrorWithKind("UNKNOWN", "unknown", "workflow_start_unavailable"),
		daemonproto.ErrorWithKind("WORKFLOW_START_UNAVAILABLE", "unknown", "workflow_start_task_not_found"),
		daemonproto.ErrorWithKind("NOT_FOUND", "unknown", "future_kind"),
		&transport.ProtocolError{Code: "WORKFLOW_START_UNAVAILABLE", Details: map[string]any{"error_kind": 3}},
	} {
		if got := daemonproto.DecodeWorkflowStartStateError(err); got != err {
			t.Fatalf("unknown %T was converted to %T", err, got)
		}
		if got := daemonproto.EncodeWorkflowStartStateError(err); got != err {
			t.Fatalf("unknown %T was encoded as %T", err, got)
		}
	}
}

func TestWorkflowStartStateErrorWirePins(t *testing.T) {
	for got, want := range map[string]string{
		daemonproto.CodeWorkflowStartUnavailable:       "WORKFLOW_START_UNAVAILABLE",
		daemonproto.CodeWorkflowStartTaskNotFound:      "NOT_FOUND",
		daemonproto.ErrorKindWorkflowStartUnavailable:  "workflow_start_unavailable",
		daemonproto.ErrorKindWorkflowStartTaskNotFound: "workflow_start_task_not_found",
	} {
		if got != want {
			t.Fatalf("public literal %q != %q", got, want)
		}
	}
	for _, err := range []error{&daemonproto.WorkflowStartUnavailableError{}, &daemonproto.WorkflowStartTaskNotFoundError{}} {
		if err.Error() == "" || daemonproto.EncodeWorkflowStartStateError(err) == nil {
			t.Fatal("blank diagnostic must have a safe default")
		}
	}
}
