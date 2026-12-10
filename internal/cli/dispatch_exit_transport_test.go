package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

type dispatchForeignExit struct {
	code  int
	cause error
}

func (e dispatchForeignExit) Error() string           { return "foreign exit carrier" }
func (e dispatchForeignExit) ExitCode() int           { return e.code }
func (e dispatchForeignExit) Unwrap() error           { return e.cause }
func (e dispatchForeignExit) DispatchOutcome() string { return "interrupted" }

func TestDispatchInterruptedExitTransport(t *testing.T) {
	interrupted := &DispatchExitError{Outcome: "interrupted", Code: 130, Cause: context.Canceled}
	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"typed", interrupted, 130},
		{"wrapped-typed", fmt.Errorf("outer: %w", interrupted), 130},
		{"generic", testExitError{code: 130}, 1},
		{"non-interrupted", &DispatchExitError{Outcome: "failed", Code: 130}, 1},
		{"spoofed-token", dispatchForeignExit{code: 130, cause: context.Canceled}, 1},
		{"first-carrier", dispatchForeignExit{code: 130, cause: interrupted}, 1},
		{"plain-cancel", context.Canceled, 1},
		{"existing-four", testExitError{code: 4}, 4},
		{"existing-upper", testExitError{code: 125}, 125},
		{"invalid-zero", testExitError{code: 0}, 1},
		{"invalid-lower", testExitError{code: 126}, 1},
		{"invalid-after", testExitError{code: 131}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := commandExitCode(tc.err); got != tc.want {
				t.Errorf("exit=%d want=%d", got, tc.want)
			}
		})
	}
}
func TestDispatchInterruptedExitProcess(t *testing.T) {
	if mode := os.Getenv("WEFT_DISPATCH_EXIT_CHILD"); mode != "" {
		if mode == "interrupted" {
			exitCommandError(fmt.Errorf("outer: %w", &DispatchExitError{Outcome: "interrupted", Code: 130, Cause: context.Canceled}))
		}
		exitCommandError(testExitError{code: 130})
		return
	}
	for _, tc := range []struct {
		name string
		want int
	}{{"interrupted", 130}, {"generic", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			child := exec.CommandContext(t.Context(), binary, "-test.run=^TestDispatchInterruptedExitProcess$")
			child.Env = append(os.Environ(), "WEFT_DISPATCH_EXIT_CHILD="+tc.name)
			out, err := child.CombinedOutput()
			if err == nil || child.ProcessState == nil {
				t.Fatalf("expected failed child: %v %s", err, out)
			}
			if got := child.ProcessState.ExitCode(); got != tc.want {
				t.Errorf("process exit=%d want=%d output=%s", got, tc.want, out)
			}
		})
	}
}
