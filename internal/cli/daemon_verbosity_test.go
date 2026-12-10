package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// The opencode-specific regression tests that used to live here moved (via
// the now-merged internal/cli/opencodeadapter package) to
// internal/executor/opencode as part of the A5 registry unification. See:
//   - opencode.TestWorkerAdapter_OpenCodeWiringRegression
//   - opencode.TestWorkerAdapter_OpenCodeProviderPrefixedModelUntouched
//   - opencode.TestWorkerAdapter_OpenCodeSkipPermissionsAddsFlag
//   - opencode.TestWorkerAdapter_WorkspaceFlowsFromExecuteParam
//   - opencode.TestWorkerAdapter_EmptyWorkspaceOmitsDirFlag
//
// The remaining tests below cover the engine-agnostic cliexec.CLIExecutor
// primitive: stdout/stderr verbosity routing.

func TestCliExecutor_VerbosityDefault_StdoutHidden(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses echo binary")
	}

	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found on PATH")
	}

	// Capture os.Stdout and os.Stderr to verify what gets displayed.
	origStdout := os.Stdout
	origStderr := os.Stderr
	defer func() {
		os.Stdout = origStdout
		os.Stderr = origStderr
	}()

	stdoutR, stdoutW, _ := os.Pipe()
	stderrR, stderrW, _ := os.Pipe()
	os.Stdout = stdoutW
	os.Stderr = stderrW

	e := &cliexec.CLIExecutor{
		Binary:    echoPath,
		Args:      []string{"hello from executor"},
		Stdin:     true,
		Verbosity: executor.VerbosityDefault,
	}

	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:          "test-1",
			Title:       "test",
			Description: "test prompt",
		},
	}

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	// Drain events.
	var events []iexecutor.Event
	for ev := range ch {
		events = append(events, ev)
	}

	// Close write ends and read captured output.
	stdoutW.Close()
	stderrW.Close()
	var stdoutBuf, stderrBuf bytes.Buffer
	stdoutBuf.ReadFrom(stdoutR)
	stderrBuf.ReadFrom(stderrR)

	// Default verbosity: stdout should NOT be displayed to terminal.
	if bytes.Contains(stdoutBuf.Bytes(), []byte("hello from executor")) {
		t.Error("default verbosity should not display executor stdout to terminal")
	}

	// But the event should still contain the output.
	if len(events) == 0 {
		t.Fatal("expected at least one event")
	}
	if ce, ok := events[0].(iexecutor.CompleteEvent); ok {
		if len(ce.Evidence) == 0 || ce.Evidence[0].Content == "" {
			t.Error("complete event should contain captured output")
		}
	} else {
		t.Errorf("expected CompleteEvent, got %T", events[0])
	}
}

func TestCliExecutor_VerbosityVerbose_StdoutShown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses echo binary")
	}

	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found on PATH")
	}

	origStdout := os.Stdout
	origStderr := os.Stderr
	defer func() {
		os.Stdout = origStdout
		os.Stderr = origStderr
	}()

	stdoutR, stdoutW, _ := os.Pipe()
	stderrR, stderrW, _ := os.Pipe()
	os.Stdout = stdoutW
	os.Stderr = stderrW

	e := &cliexec.CLIExecutor{
		Binary:    echoPath,
		Args:      []string{"hello verbose"},
		Stdin:     true,
		Verbosity: executor.VerbosityVerbose,
	}

	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:          "test-2",
			Title:       "test",
			Description: "test prompt",
		},
	}

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	for range ch {
	}

	stdoutW.Close()
	stderrW.Close()
	var stdoutBuf, stderrBuf bytes.Buffer
	stdoutBuf.ReadFrom(stdoutR)
	stderrBuf.ReadFrom(stderrR)

	// Verbose: stdout SHOULD be displayed to terminal.
	if !bytes.Contains(stdoutBuf.Bytes(), []byte("hello verbose")) {
		t.Error("verbose verbosity should display executor stdout to terminal")
	}
}

func TestCliExecutor_VerbosityQuiet_NothingShown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses echo binary")
	}

	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not found on PATH")
	}

	origStdout := os.Stdout
	origStderr := os.Stderr
	defer func() {
		os.Stdout = origStdout
		os.Stderr = origStderr
	}()

	stdoutR, stdoutW, _ := os.Pipe()
	stderrR, stderrW, _ := os.Pipe()
	os.Stdout = stdoutW
	os.Stderr = stderrW

	e := &cliexec.CLIExecutor{
		Binary:    echoPath,
		Args:      []string{"hello quiet"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:          "test-3",
			Title:       "test",
			Description: "test prompt",
		},
	}

	ch, err := e.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	for range ch {
	}

	stdoutW.Close()
	stderrW.Close()
	var stdoutBuf, stderrBuf bytes.Buffer
	stdoutBuf.ReadFrom(stdoutR)
	stderrBuf.ReadFrom(stderrR)

	// Quiet: neither stdout nor stderr should be displayed.
	if bytes.Contains(stdoutBuf.Bytes(), []byte("hello quiet")) {
		t.Error("quiet verbosity should not display executor stdout to terminal")
	}
	// stderr would only contain slog output, not "hello quiet" from echo.
}

// TestCliExecutor_WorkspaceFlowsFromExecuteParam asserts a prior
// signature change: the workspace is supplied by the explicit Execute()
// parameter, not by any setter or per-instance state. This test
// exists alongside the equivalent opencode worker-adapter test to lock the
// generic primitive's contract independently.
func TestCliExecutor_WorkspaceFlowsFromExecuteParam(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses /bin/pwd")
	}
	pwdPath, err := exec.LookPath("pwd")
	if err != nil {
		t.Skip("pwd not on PATH")
	}
	wsDir := t.TempDir()

	e := &cliexec.CLIExecutor{
		Binary:    pwdPath,
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "ws", Description: "test"},
	}
	ch, err := e.Execute(context.Background(), wsDir, quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var ce iexecutor.CompleteEvent
	for ev := range ch {
		if c, ok := ev.(iexecutor.CompleteEvent); ok {
			ce = c
		}
	}
	if len(ce.Evidence) == 0 {
		t.Fatal("expected evidence")
	}
	// /bin/pwd may resolve symlinks differently across platforms (e.g.
	// macOS exposes /tmp as a symlink to /private/tmp). Compare against
	// both the requested path and its EvalSymlinks form.
	got := string(bytes.TrimSpace([]byte(ce.Evidence[0].Content)))
	resolved, _ := filepath.EvalSymlinks(wsDir)
	if got != wsDir && got != resolved {
		t.Errorf("expected pwd to report workspace %q (or its resolved form %q), got %q", wsDir, resolved, got)
	}
}
