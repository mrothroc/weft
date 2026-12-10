package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// drain reads all events from the executor channel and returns them, plus
// whichever terminal event (CompleteEvent or FailedEvent) showed up.
func drain(t *testing.T, ch <-chan iexecutor.Event) (events []iexecutor.Event, terminal iexecutor.Event) {
	t.Helper()
	for ev := range ch {
		events = append(events, ev)
		switch ev.(type) {
		case iexecutor.CompleteEvent, iexecutor.FailedEvent:
			terminal = ev
		}
	}
	return events, terminal
}

func newQuest(id, description string) *iexecutor.Quest {
	return &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{
			ID:          id,
			Title:       "test task",
			Description: description,
		},
	}
}

// failingShellCLI runs script via /bin/sh through a CLIExecutor and returns the
// FailedEvent it emits.
//
// It owns the setup every ExitError-reason test shares — the platform skip, the
// sh lookup, the executor literal, Execute, drain, and the terminal type
// assertion — so each test states only its own fixture and its own assertions.
// Any setup problem fails the calling test via t.Fatalf (or t.Skip when the
// environment lacks sh).
func failingShellCLI(t *testing.T, script, questID string) iexecutor.FailedEvent {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	e := &CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", script},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest(questID, "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	fe, ok := terminal.(iexecutor.FailedEvent)
	if !ok {
		t.Fatalf("expected FailedEvent; got %T", terminal)
	}
	return fe
}

// TestCLIExecutor_TrailingPositionalPrompt asserts that when Stdin=false the
// prompt is appended to Args as the trailing positional argument and stdin
// is left unset.
func TestCLIExecutor_TrailingPositionalPrompt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/echo")
	}
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}

	e := &CLIExecutor{
		Binary:    echoPath,
		Args:      []string{"--flag", "value"},
		Stdin:     false,
		Verbosity: executor.VerbosityQuiet,
	}

	ch, err := e.Execute(context.Background(), "", newQuest("t1", "hello world"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)

	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T: %+v", terminal, terminal)
	}
	if len(ce.Evidence) == 0 {
		t.Fatal("expected evidence")
	}
	out := ce.Evidence[0].Content
	// echo prints its argv joined by spaces. Stdin=false → prompt must be
	// the trailing positional argument.
	if !strings.Contains(out, "--flag value hello world") {
		t.Errorf("expected trailing positional prompt; got: %q", out)
	}
}

// TestCLIExecutor_StdinJSONMode asserts that when Stdin=true the prompt is
// NOT appended to argv (it goes via stdin as marshalled Quest JSON).
func TestCLIExecutor_StdinJSONMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/cat")
	}
	catPath, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat not available")
	}

	e := &CLIExecutor{
		Binary:    catPath,
		Args:      nil, // cat with no args reads stdin
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	ch, err := e.Execute(context.Background(), "", newQuest("t2", "ignored when Stdin=true"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)

	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T", terminal)
	}
	out := ce.Evidence[0].Content
	// cat echoes stdin: should be the marshalled Quest, not the prompt.
	var parsed iexecutor.Quest
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("Stdin mode should send marshalled Quest JSON; got %q (err: %v)", out, err)
	}
	if parsed.Task.ID != "t2" {
		t.Errorf("Stdin payload missing task id; got: %+v", parsed.Task)
	}
}

func TestCLIExecutor_PromptOverrideStdinMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/cat")
	}
	catPath, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat not available")
	}

	e := &CLIExecutor{
		Binary:    catPath,
		Stdin:     true,
		Prompt:    "custom prompt payload",
		Verbosity: executor.VerbosityQuiet,
	}

	ch, err := e.Execute(context.Background(), "", newQuest("prompt-stdin", "quest description must not be used"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)

	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T", terminal)
	}
	if got := ce.Evidence[0].Content; got != "custom prompt payload" {
		t.Fatalf("stdin payload = %q, want exact prompt override", got)
	}
	if strings.Contains(ce.Evidence[0].Content, "prompt-stdin") {
		t.Fatalf("stdin payload should not include quest JSON: %q", ce.Evidence[0].Content)
	}
}

func TestCLIExecutor_PromptOverrideTrailingArg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/echo")
	}
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}

	e := &CLIExecutor{
		Binary:    echoPath,
		Args:      []string{"prefix"},
		Stdin:     false,
		Prompt:    "custom prompt payload",
		Verbosity: executor.VerbosityQuiet,
	}

	ch, err := e.Execute(context.Background(), "", newQuest("prompt-arg", "quest description must not be used"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)

	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T", terminal)
	}
	got := strings.TrimSpace(ce.Evidence[0].Content)
	if got != "prefix custom prompt payload" {
		t.Fatalf("stdout = %q, want override as trailing positional arg", got)
	}
	if strings.Contains(got, "quest description must not be used") {
		t.Fatalf("trailing arg should not use task description: %q", got)
	}
}

// TestCLIExecutor_FallbackPromptFromTaskSpec asserts an empty
// Task.Description falls back to the marshalled Quest JSON as the
// trailing positional prompt.
func TestCLIExecutor_FallbackPromptFromTaskSpec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/echo")
	}
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}

	e := &CLIExecutor{
		Binary:    echoPath,
		Stdin:     false,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest("t3", ""))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent; got %T", terminal)
	}
	if !strings.Contains(ce.Evidence[0].Content, `"id":"t3"`) {
		t.Errorf("empty Description should fall back to JSON spec; got: %q", ce.Evidence[0].Content)
	}
}

// TestCLIExecutor_WorkspaceFlowsToCwd asserts the per-call workspace
// argument flows through to cmd.Dir. Uses /bin/pwd to print the cwd.
func TestCLIExecutor_WorkspaceFlowsToCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/pwd")
	}
	pwdPath, err := exec.LookPath("pwd")
	if err != nil {
		t.Skip("pwd not available")
	}
	wsDir := t.TempDir()

	e := &CLIExecutor{
		Binary:    pwdPath,
		Stdin:     true, // suppress trailing positional prompt
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), wsDir, newQuest("t4", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent; got %T", terminal)
	}
	got := strings.TrimSpace(ce.Evidence[0].Content)
	// On macOS /tmp is symlinked; resolve before comparing.
	resolvedWS, _ := filepath.EvalSymlinks(wsDir)
	resolvedGot, _ := filepath.EvalSymlinks(got)
	if resolvedGot != resolvedWS {
		t.Errorf("workspace did not flow to cmd.Dir; expected %q, got %q", resolvedWS, resolvedGot)
	}
}

// TestCLIExecutor_EmptyWorkspaceInheritsCwd asserts that an empty workspace
// falls back to the daemon's inherited cwd.
func TestCLIExecutor_EmptyWorkspaceInheritsCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/pwd")
	}
	pwdPath, err := exec.LookPath("pwd")
	if err != nil {
		t.Skip("pwd not available")
	}
	expected, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	e := &CLIExecutor{
		Binary:    pwdPath,
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest("t5", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent; got %T", terminal)
	}
	got := strings.TrimSpace(ce.Evidence[0].Content)
	resolvedGot, _ := filepath.EvalSymlinks(got)
	resolvedExpected, _ := filepath.EvalSymlinks(expected)
	if resolvedGot != resolvedExpected {
		t.Errorf("empty workspace should inherit cwd; got %q, want %q", resolvedGot, resolvedExpected)
	}
}

// TestCLIExecutor_FailedEventOnMissingBinary asserts that a non-existent
// binary produces a FailedEvent rather than panicking or hanging.
func TestCLIExecutor_FailedEventOnMissingBinary(t *testing.T) {
	e := &CLIExecutor{
		Binary:    "/nonexistent/binary-that-should-not-exist-cliexec-test",
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest("t6", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	if _, ok := terminal.(iexecutor.FailedEvent); !ok {
		t.Errorf("expected FailedEvent for missing binary; got %T", terminal)
	}
}

// TestCLIExecutor_FailedEventOnNonZeroExit asserts that a non-zero exit code
// produces a FailedEvent with stderr included in the reason.
func TestCLIExecutor_FailedEventOnNonZeroExit(t *testing.T) {
	fe := failingShellCLI(t, "echo boom on stderr 1>&2; exit 7", "t7")
	if !strings.Contains(fe.Reason, "exit") {
		t.Errorf("reason should mention exit error; got: %q", fe.Reason)
	}
	if !strings.Contains(fe.Reason, "boom on stderr") {
		t.Errorf("reason should include captured stderr; got: %q", fe.Reason)
	}
}

// TestCLIExecutor_ExitErrorReasonIncludesStdoutExcerpt asserts that a failing
// subprocess's captured stdout reaches the operator-facing reason. Before this,
// the reason carried only stderr, so a CLI that reports its failure on stdout
// produced a reason with an empty "stderr:" field and nothing else —
// indistinguishable from a crash.
func TestCLIExecutor_ExitErrorReasonIncludesStdoutExcerpt(t *testing.T) {
	fe := failingShellCLI(t, "echo the-real-diagnostic-on-stdout; exit 9", "excerpt-stdout-only")
	if !strings.Contains(fe.Reason, "the-real-diagnostic-on-stdout") {
		t.Errorf("reason should include the stdout diagnostic; got: %q", fe.Reason)
	}
	if !strings.Contains(fe.Reason, "stdout (tail):") {
		t.Errorf("reason should label the stdout excerpt so the stream is identifiable; got: %q", fe.Reason)
	}
}

// TestCLIExecutor_ExitErrorReasonKeepsStdoutWhenStderrIsAlsoPresent is the
// load-bearing regression guard for this fix's motivating case.
//
// A non-blank stderr must NOT suppress the stdout excerpt. Measured reality: the
// deprecated-model failure writes only a deprecation notice to stderr — text
// that also appears on SUCCESSFUL runs of an older-but-live model — while the
// actual rejection is on stdout. An implementation that conditions the excerpt
// on stderr being blank is therefore inert for exactly the failure it was
// written to explain, and this test fails it.
func TestCLIExecutor_ExitErrorReasonKeepsStdoutWhenStderrIsAlsoPresent(t *testing.T) {
	fe := failingShellCLI(t, "echo misleading-greeting 1>&2; echo actual-rejection-on-stdout; exit 9", "excerpt-both-streams")
	if !strings.Contains(fe.Reason, "misleading-greeting") {
		t.Errorf("reason must still carry stderr (unchanged contract); got: %q", fe.Reason)
	}
	if !strings.Contains(fe.Reason, "actual-rejection-on-stdout") {
		t.Errorf("non-blank stderr must NOT suppress the stdout excerpt; got: %q", fe.Reason)
	}
}

// TestCLIExecutor_ExitErrorReasonExcerptIsBoundedAndRuneSafe asserts the excerpt
// stays small enough for a per-attempt failure record and never ends mid-rune.
func TestCLIExecutor_ExitErrorReasonExcerptIsBoundedAndRuneSafe(t *testing.T) {
	// > limit bytes of multi-byte runes, so the cut lands mid-sequence unless
	// the implementation advances to a rune boundary.
	fe := failingShellCLI(t, "i=0; while [ $i -lt 400 ]; do printf 'é'; i=$((i+1)); done; printf 'TAIL-END'; exit 9", "excerpt-bounded")
	if !utf8.ValidString(fe.Reason) {
		t.Errorf("reason is not valid UTF-8; the excerpt cut split a rune: %q", fe.Reason)
	}
	idx := strings.Index(fe.Reason, "stdout (tail): ")
	if idx < 0 {
		t.Fatalf("reason is missing the stdout excerpt; got: %q", fe.Reason)
	}
	excerpt := fe.Reason[idx+len("stdout (tail): "):]
	if !strings.HasPrefix(excerpt, "…") {
		t.Errorf("oversized stdout should be truncated with a marker; got prefix %q", excerpt[:min(24, len(excerpt))])
	}
	if !strings.HasSuffix(excerpt, "TAIL-END") {
		t.Errorf("excerpt must keep the TAIL (where a CLI's terminal error lands); got suffix %q", excerpt[max(0, len(excerpt)-24):])
	}
	if len(excerpt) > failureStdoutExcerptLimit+len("…") {
		t.Errorf("excerpt is unbounded: %d bytes (limit %d)", len(excerpt), failureStdoutExcerptLimit)
	}
}

func TestCLIExecutor_FailedEventCarriesEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	e := &CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", "echo failed-stdout; echo failed-stderr 1>&2; exit 7"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest("failed-evidence", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	fe, ok := terminal.(iexecutor.FailedEvent)
	if !ok {
		t.Fatalf("expected FailedEvent for non-zero exit; got %T", terminal)
	}
	if !strings.Contains(fe.Reason, "failed-stderr") {
		t.Fatalf("reason should still include stderr text; got: %q", fe.Reason)
	}
	if len(fe.Evidence) != 2 {
		t.Fatalf("expected 2 evidence entries (stdout + stderr); got %d: %+v", len(fe.Evidence), fe.Evidence)
	}
	if fe.Evidence[0].Type != iexecutor.EvidenceTypeOutput ||
		!strings.Contains(fe.Evidence[0].Content, "failed-stdout") ||
		fe.Evidence[0].Source != filepath.Base(shPath) {
		t.Fatalf("evidence[0] should be stdout output from binary; got: %+v", fe.Evidence[0])
	}
	if fe.Evidence[1].Type != iexecutor.EvidenceTypeLogs ||
		!strings.Contains(fe.Evidence[1].Content, "failed-stderr") ||
		fe.Evidence[1].Source != filepath.Base(shPath) {
		t.Fatalf("evidence[1] should be stderr logs from binary; got: %+v", fe.Evidence[1])
	}
}

// TestCLIExecutor_VerbosityRouting asserts:
//   - VerbosityQuiet: nothing on os.Stdout / os.Stderr
//   - VerbosityVerbose: stdout reaches os.Stdout, stderr reaches os.Stderr
//   - VerbosityDefault: stdout reaches os.Stderr (operator visible),
//     subprocess stderr is suppressed from the operator's stderr channel
//
// Captured evidence (CompleteEvent.Evidence) is verbosity-independent.
func TestCLIExecutor_VerbosityRouting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	cases := []struct {
		name        string
		verbosity   executor.Verbosity
		wantStdout  bool // "STDOUT-MARKER" should appear on os.Stdout
		wantStderrM bool // "STDERR-MARKER" should appear on os.Stderr
	}{
		{"quiet", executor.VerbosityQuiet, false, false},
		{"verbose", executor.VerbosityVerbose, true, true},
		{"default-routes-stdout-to-stderr", executor.VerbosityDefault, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			origStdout, origStderr := os.Stdout, os.Stderr
			defer func() { os.Stdout, os.Stderr = origStdout, origStderr }()
			rOut, wOut, _ := os.Pipe()
			rErr, wErr, _ := os.Pipe()
			os.Stdout = wOut
			os.Stderr = wErr

			e := &CLIExecutor{
				Binary:    shPath,
				Args:      []string{"-c", "echo STDOUT-MARKER; echo STDERR-MARKER 1>&2"},
				Stdin:     true,
				Verbosity: tc.verbosity,
			}
			ch, err := e.Execute(context.Background(), "", newQuest("v1", "noop"))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			drain(t, ch)
			wOut.Close()
			wErr.Close()
			var bufOut, bufErr bytes.Buffer
			bufOut.ReadFrom(rOut)
			bufErr.ReadFrom(rErr)

			gotStdout := strings.Contains(bufOut.String(), "STDOUT-MARKER")
			gotStderrM := strings.Contains(bufErr.String(), "STDERR-MARKER")

			if gotStdout != tc.wantStdout {
				t.Errorf("os.Stdout STDOUT-MARKER: got=%v, want=%v (captured: %q)", gotStdout, tc.wantStdout, bufOut.String())
			}
			if gotStderrM != tc.wantStderrM {
				t.Errorf("os.Stderr STDERR-MARKER: got=%v, want=%v (captured: %q)", gotStderrM, tc.wantStderrM, bufErr.String())
			}
		})
	}
}

// TestCLIExecutor_TimeoutEmitsFailedEvent asserts that a spec-level Timeout > 0
// bounds the subprocess wall-clock duration AND, because the result is
// classified as execproc.Timeout and delivered via resultCh, emitTerminal
// produces a terminal FailedEvent. This guarantees callers waiting on the event
// channel always receive a terminal signal rather than a bare channel close.
func TestCLIExecutor_TimeoutEmitsFailedEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sleep")
	}
	sleepPath, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep not available")
	}

	e := &CLIExecutor{
		Binary:    sleepPath,
		Args:      []string{"30"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
		Timeout:   200 * time.Millisecond,
	}
	start := time.Now()
	ch, err := e.Execute(context.Background(), "", newQuest("t8", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	elapsed := time.Since(start)

	// Confirm we actually exited around the timeout, not after sleep 30.
	if elapsed > 10*time.Second {
		t.Errorf("Execute did not return on timeout; elapsed=%v", elapsed)
	}
	fe, ok := terminal.(iexecutor.FailedEvent)
	if !ok {
		t.Fatalf("timeout should emit a FailedEvent; got %T: %+v", terminal, terminal)
	}
	if !strings.Contains(fe.Reason, "timed out") {
		t.Errorf("FailedEvent.Reason should describe the timeout; got %q", fe.Reason)
	}
	if fe.TaskID != "t8" {
		t.Errorf("FailedEvent.TaskID = %q, want t8", fe.TaskID)
	}
}

// The distinct parent-context-cancellation path (pumpEvents observes ctx.Done()
// and intentionally emits NO terminal event) is characterized by
// TestCharacterization_ParentContextCancelNoTerminalEvent in
// characterization_test.go and is unchanged by this fix.

// TestCLIExecutor_emitTerminalCancelledHonorsParentCtx unit-tests the gate that
// guards the race the Timeout/Cancelled terminal-event change could otherwise
// introduce: a Cancelled result can reach emitTerminal via resultCh even when
// the parent ctx was cancelled (pumpEvents' select between resultCh and
// ctx.Done() is a race when both are ready). emitTerminal must emit NO terminal
// event when the caller cancelled the parent ctx, and a FailedEvent only when
// the cancellation was not caller-initiated. Driving emitTerminal directly makes
// this deterministic, independent of subprocess scheduling.
func TestCLIExecutor_emitTerminalCancelledHonorsParentCtx(t *testing.T) {
	e := &CLIExecutor{Binary: "/bin/whatever"}
	cancelled := execproc.Result{Class: execproc.Cancelled, Err: context.Canceled}

	t.Run("parent ctx cancelled -> no terminal event", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		ch := make(chan iexecutor.Event, 1)
		e.emitTerminal(ctx, ch, "task-c", cancelled)
		close(ch)
		if ev, ok := <-ch; ok {
			t.Fatalf("caller-cancelled ctx must emit no terminal event; got %T: %+v", ev, ev)
		}
	})

	t.Run("ctx not cancelled -> FailedEvent", func(t *testing.T) {
		ch := make(chan iexecutor.Event, 1)
		e.emitTerminal(context.Background(), ch, "task-c", cancelled)
		close(ch)
		ev, ok := <-ch
		if !ok {
			t.Fatal("non-caller cancellation should emit a terminal FailedEvent")
		}
		fe, ok := ev.(iexecutor.FailedEvent)
		if !ok {
			t.Fatalf("expected FailedEvent; got %T: %+v", ev, ev)
		}
		if !strings.Contains(fe.Reason, "cancelled") {
			t.Errorf("FailedEvent.Reason should describe the cancellation; got %q", fe.Reason)
		}
	})
}

// TestCLIExecutor_emitTerminalTimeoutEmitsFailed unit-tests the Timeout branch
// directly: a spec-level timeout (parent ctx NOT cancelled) always emits a
// terminal FailedEvent carrying evidence.
func TestCLIExecutor_emitTerminalTimeoutEmitsFailed(t *testing.T) {
	e := &CLIExecutor{Binary: "/bin/whatever"}
	res := execproc.Result{Class: execproc.Timeout, Err: context.DeadlineExceeded, Stdout: "partial"}
	ch := make(chan iexecutor.Event, 1)
	e.emitTerminal(context.Background(), ch, "task-t", res)
	close(ch)
	ev, ok := <-ch
	if !ok {
		t.Fatal("timeout should emit a terminal FailedEvent")
	}
	fe, ok := ev.(iexecutor.FailedEvent)
	if !ok {
		t.Fatalf("expected FailedEvent; got %T: %+v", ev, ev)
	}
	if !strings.Contains(fe.Reason, "timed out") {
		t.Errorf("FailedEvent.Reason should describe the timeout; got %q", fe.Reason)
	}
	if len(fe.Evidence) == 0 {
		t.Error("timeout FailedEvent should carry evidence (partial stdout/stderr)")
	}
}

// TestCLIExecutor_CompleteEventCarriesStdoutAndStderr asserts both stdout
// and stderr appear in CompleteEvent.Evidence (output + logs respectively)
// for a successful run.
func TestCLIExecutor_CompleteEventCarriesStdoutAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	e := &CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", "echo on-stdout; echo on-stderr 1>&2"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}
	ch, err := e.Execute(context.Background(), "", newQuest("t9", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	_, terminal := drain(t, ch)
	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent; got %T", terminal)
	}
	if len(ce.Evidence) != 2 {
		t.Fatalf("expected 2 evidence entries (stdout + stderr); got %d: %+v", len(ce.Evidence), ce.Evidence)
	}
	if ce.Evidence[0].Type != iexecutor.EvidenceTypeOutput || !strings.Contains(ce.Evidence[0].Content, "on-stdout") {
		t.Errorf("evidence[0] should be EvidenceTypeOutput with stdout; got: %+v", ce.Evidence[0])
	}
	if ce.Evidence[1].Type != iexecutor.EvidenceTypeLogs || !strings.Contains(ce.Evidence[1].Content, "on-stderr") {
		t.Errorf("evidence[1] should be EvidenceTypeLogs with stderr; got: %+v", ce.Evidence[1])
	}
}

func TestCLIExecutor_StdoutTransformFeedsProgressAndEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	e := &CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", "printf 'raw-one'; sleep 1; printf ' raw-two'"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
		// The transform uppercases bytes and routes them to BOTH the live tee
		// (progress ring) and the capture sink (evidence), exercising the
		// two-writer hook signature.
		StdoutTransform: func(capture, tee io.Writer) io.Writer {
			return upperWriter{capture: capture, tee: tee}
		},
	}
	ch, err := e.Execute(context.Background(), "", newQuest("transform", "noop"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, terminal := drain(t, ch)

	var sawProgress bool
	for _, ev := range events {
		if pe, ok := ev.(iexecutor.ProgressEvent); ok && strings.Contains(pe.Output, "RAW-ONE") {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatalf("expected transformed progress output, events=%#v", events)
	}

	ce, ok := terminal.(iexecutor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T", terminal)
	}
	if got, want := ce.Evidence[0].Content, "RAW-ONE RAW-TWO"; got != want {
		t.Fatalf("evidence stdout = %q, want transformed %q", got, want)
	}
}

// upperWriter uppercases stdout and fans it to both the capture sink and the
// live tee, demonstrating that StdoutTransform can drive both.
type upperWriter struct {
	capture io.Writer
	tee     io.Writer
}

func (w upperWriter) Write(p []byte) (int, error) {
	up := []byte(strings.ToUpper(string(p)))
	if w.tee != nil {
		if _, err := w.tee.Write(up); err != nil {
			return 0, err
		}
	}
	if _, err := w.capture.Write(up); err != nil {
		return 0, err
	}
	return len(p), nil
}
