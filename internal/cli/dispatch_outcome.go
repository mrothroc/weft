package cli

import (
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

// DispatchExitError carries the invocation observation, never report authority.
// The outcome token is the script contract; the code is its numeric mapping.
type DispatchExitError struct {
	Outcome string
	Code    int
	Cause   error
}

func (e *DispatchExitError) Error() string {
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return fmt.Sprintf("foreground run %s", e.Outcome)
}
func (e *DispatchExitError) Unwrap() error { return e.Cause }
func (e *DispatchExitError) ExitCode() int { return e.Code }

func classifyDispatch(out dispatch.DispatchOutcome, err error) (string, int) {
	outcome, code := dispatch.ClassifyOutcome(out, err)
	// The presentation failure is CLI rendering; it outranks the settled taxonomy
	// but never the earlier delivery and recovery branches.
	if outcome == "delivery_unconfirmed" || outcome == "recovery_required" {
		return outcome, code
	}
	var presentation *dispatchPresentationError
	if errors.As(err, &presentation) {
		return "infrastructure_error", 2
	}
	return outcome, code
}
