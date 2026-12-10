package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// AC3: an engine-auth preflight refusal follows the existing pre-effect refusal
// convention on the CLI dispatch line: outcome=refused, exit_code=2, with the
// typed error kind and a login remedy.
func TestEngineAuthPreflightRefusalLine(t *testing.T) {
	cause := &iexecutor.EngineAuthUnavailableError{Engine: "claude"}
	var out bytes.Buffer
	err := renderDispatchOutcome(&out, dispatch.DispatchOutcome{}, cause)
	line := out.String()
	for _, want := range []string{
		"outcome=refused exit_code=2",
		`error_kind="ENGINE_AUTH_UNAVAILABLE"`,
		"next_step=",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("dispatch line missing %q:\n%s", want, line)
		}
	}
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Outcome != "refused" || exit.Code != 2 {
		t.Fatalf("exit = %+v, want refused/2", exit)
	}
}
