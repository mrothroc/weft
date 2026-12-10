package provider

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// This provider module imports no host package and uses only public contracts.
func TestWorkflowStartStatePublicErrors(t *testing.T) {
	for _, input := range []error{
		&daemonproto.WorkflowStartUnavailableError{Message: "public outage"},
		&daemonproto.WorkflowStartTaskNotFoundError{Message: "public missing task"},
	} {
		var pe *transport.ProtocolError
		if !errors.As(daemonproto.EncodeWorkflowStartStateError(input), &pe) {
			t.Fatal("provider encoder did not produce the shared envelope")
		}
		raw, err := json.Marshal(transport.Response{Error: pe})
		if err != nil {
			t.Fatal(err)
		}
		var response transport.Response
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		_, cause := daemonproto.DecodeDaemonResponse(daemonproto.MethodWorkflowStartState, &response)
		decoded := daemonproto.DecodeWorkflowStartStateError(cause)
		var unavailable *daemonproto.WorkflowStartUnavailableError
		var missing *daemonproto.WorkflowStartTaskNotFoundError
		if !errors.Is(decoded, cause) || !(errors.As(decoded, &unavailable) || errors.As(decoded, &missing)) {
			t.Fatalf("public codec lost typed failure: %v", decoded)
		}
	}
}
