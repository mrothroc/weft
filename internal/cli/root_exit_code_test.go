package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

type testExitError struct{ code int }

func (e testExitError) Error() string { return "exit" }
func (e testExitError) ExitCode() int { return e.code }

func TestCommandExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "plain", err: testPlainError("plain"), want: 1},
		{name: "policy", err: testExitError{code: 1}, want: 1},
		{name: "operational", err: testExitError{code: 2}, want: 2},
		{name: "other command code four", err: testExitError{code: 4}, want: 4},
		{name: "upper accepted boundary", err: testExitError{code: 125}, want: 125},
		{name: "invalid zero", err: testExitError{code: 0}, want: 1},
		{name: "invalid negative", err: testExitError{code: -1}, want: 1},
		{name: "invalid large", err: testExitError{code: 126}, want: 1},
		{name: "generic sigint code", err: testExitError{code: 130}, want: 1},
		{name: "wrapped generic sigint code", err: fmt.Errorf("outer: %w", testExitError{code: 130}), want: 1},
		{name: "other signal code", err: testExitError{code: 131}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := commandExitCode(tt.err); got != tt.want {
				t.Fatalf("commandExitCode() = %d, want %d", got, tt.want)
			}
		})
	}
}

type testPlainError string

func (e testPlainError) Error() string { return string(e) }

func TestExitCommandError(t *testing.T) {
	if os.Getenv("WEFT_EXIT_ERROR_CHILD") == "1" {
		exitCommandError(fmt.Errorf("initializing application: %w", testExitError{code: 2}))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestExitCommandError$")
	child.Env = append(os.Environ(), "WEFT_EXIT_ERROR_CHILD=1")
	out, err := child.CombinedOutput()
	if err == nil || child.ProcessState == nil {
		t.Fatalf("expected exit: %v", err)
	}
	code := child.ProcessState.ExitCode()
	t.Logf("wrapped startup error: exit=%d output=%s", code, out)
	if code != 2 || !strings.Contains(string(out), "Error: initializing application: exit") {
		t.Fatalf("exit=%d output=%s", code, out)
	}
}
