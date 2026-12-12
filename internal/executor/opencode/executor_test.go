package opencode

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func skipWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh scripts")
	}
}

func writeMockScript(t *testing.T, dir, name, content string) string {
	t.Helper()
	script := filepath.Join(dir, name)
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
	return script
}

func collectEvents(t *testing.T, ch <-chan executor.Event) []executor.Event {
	t.Helper()
	var events []executor.Event
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func terminalEvent(events []executor.Event) executor.Event {
	for _, ev := range events {
		switch ev.(type) {
		case executor.CompleteEvent, executor.FailedEvent:
			return ev
		}
	}
	return nil
}

func runExecute(t *testing.T, e *Executor, workspace string, quest *executor.Quest) []executor.Event {
	t.Helper()
	ch, err := e.Execute(context.Background(), workspace, quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return collectEvents(t, ch)
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	trimmed := strings.TrimRight(string(data), "\n")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "\n")
}

func TestExecute_PromptPassedViaStdin(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	stdinFile := filepath.Join(dir, "stdin.txt")
	argsFile := filepath.Join(dir, "args.txt")
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
printf '%s\n' "$@" > "${0%/*}/args.txt"
cat > "${0%/*}/stdin.txt"
`)

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, "", minimalQuest())
	if _, ok := terminalEvent(events).(executor.CompleteEvent); !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}

	stdinData, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("reading stdin capture: %v", err)
	}
	prompt := string(stdinData)
	if !strings.Contains(prompt, "# Task: Token Forwarding Test") {
		t.Fatalf("stdin prompt = %q, want built task prompt", prompt)
	}

	argsData, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("reading args capture: %v", err)
	}
	if strings.Contains(string(argsData), "# Task:") || strings.Contains(string(argsData), "Token Forwarding Test") {
		t.Fatalf("prompt should not appear in argv; args capture: %q", string(argsData))
	}
}

// TestExecute_RunnerTailRenderedOnce drives the real in-process adapter: it
// hands BuildQuestPromptBody to the CLI executor and buildSpec appends the
// runner tail once. A revision round with a deadline must reach the child with
// exactly one limits block and one review block.
func TestExecute_RunnerTailRenderedOnce(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	stdinFile := filepath.Join(dir, "stdin.txt")
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > "${0%/*}/stdin.txt"
`)

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task:     executor.TaskIdentity{ID: "t1", Title: "Pace", Description: "do the work"},
		Revision: &executor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []executor.GateFinding{{Severity: "error", Message: "repair"}}},
		Limits:   executor.RunLimits{Deadline: time.Now().Add(42 * time.Minute), RevisionUsed: 1, RevisionLimit: 3},
	}
	events := runExecute(t, e, "", quest)
	if _, ok := terminalEvent(events).(executor.CompleteEvent); !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}

	stdinData, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("reading stdin capture: %v", err)
	}
	prompt := string(stdinData)
	if n := strings.Count(prompt, "## Limits"); n != 1 {
		t.Errorf("## Limits count = %d, want 1:\n%s", n, prompt)
	}
	if n := strings.Count(prompt, "BEGIN REVIEW DATA"); n != 1 {
		t.Errorf("BEGIN REVIEW DATA count = %d, want 1:\n%s", n, prompt)
	}
}

func TestExecute_GeneratedArgs(t *testing.T) {
	skipWindows(t)

	cases := []struct {
		name  string
		model string
		want  []string
	}{
		{name: "empty-model", model: "", want: []string{"run"}},
		{name: "with-model", model: "kimi-k2.5", want: []string{"run", "-m", "kimi-k2.5"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			argsFile := filepath.Join(dir, "args.txt")
			script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
printf '%s\n' "$@" > "${0%/*}/args.txt"
cat > /dev/null
`)

			e := NewExecutor(Config{BinaryPath: script, Model: tc.model, Timeout: executortest.Timeout()})
			events := runExecute(t, e, "", minimalQuest())
			if _, ok := terminalEvent(events).(executor.CompleteEvent); !ok {
				t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
			}

			got := readLines(t, argsFile)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("argv = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestExecute_WorkspaceFlowsToCwd(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > /dev/null
pwd
`)
	workDir := t.TempDir()

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, workDir, minimalQuest())
	complete, ok := terminalEvent(events).(executor.CompleteEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}
	assertEvidenceCwd(t, complete.Evidence, workDir)
}

func TestExecute_RootExtraOverridesWorkspace(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > /dev/null
pwd
`)
	rootDir := t.TempDir()
	workspaceDir := t.TempDir()
	quest := minimalQuest()
	quest.Context.Extra = map[string]any{"root": rootDir}

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, workspaceDir, quest)
	complete, ok := terminalEvent(events).(executor.CompleteEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}
	assertEvidenceCwd(t, complete.Evidence, rootDir)
}

func TestExecute_EmptyWorkspaceInheritsCwd(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > /dev/null
pwd
`)
	expected, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, "", minimalQuest())
	complete, ok := terminalEvent(events).(executor.CompleteEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}
	assertEvidenceCwd(t, complete.Evidence, expected)
}

func assertEvidenceCwd(t *testing.T, evidence []executor.Evidence, want string) {
	t.Helper()
	if len(evidence) == 0 {
		t.Fatal("expected output evidence")
	}
	got := strings.TrimSpace(evidence[0].Content)
	resolvedGot, _ := filepath.EvalSymlinks(got)
	resolvedWant, _ := filepath.EvalSymlinks(want)
	if resolvedGot != resolvedWant {
		t.Fatalf("cwd evidence = %q, want %q", resolvedGot, resolvedWant)
	}
}

func TestExecute_CompleteEventEvidence(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > /dev/null
echo success-stdout
echo success-stderr 1>&2
`)

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, "", minimalQuest())
	complete, ok := terminalEvent(events).(executor.CompleteEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want CompleteEvent", terminalEvent(events))
	}
	if len(complete.Evidence) != 2 {
		t.Fatalf("evidence count = %d, want 2: %+v", len(complete.Evidence), complete.Evidence)
	}
	// Changed from the pre-refactor hand-assembled "opencode exec" source:
	// cliexec evidence uses the concrete binary path.
	if complete.Evidence[0].Type != executor.EvidenceTypeOutput ||
		!strings.Contains(complete.Evidence[0].Content, "success-stdout") ||
		complete.Evidence[0].Source != "opencode" {
		t.Fatalf("stdout evidence = %+v, want output from script", complete.Evidence[0])
	}
	if complete.Evidence[1].Type != executor.EvidenceTypeLogs ||
		!strings.Contains(complete.Evidence[1].Content, "success-stderr") ||
		complete.Evidence[1].Source != "opencode" {
		t.Fatalf("stderr evidence = %+v, want logs from script", complete.Evidence[1])
	}
}

func TestExecute_FailedEventShape(t *testing.T) {
	skipWindows(t)

	dir := t.TempDir()
	script := writeMockScript(t, dir, "mock-opencode", `#!/bin/sh
cat > /dev/null
echo failed-stdout
echo failed-stderr 1>&2
exit 7
`)

	e := NewExecutor(Config{BinaryPath: script, Timeout: executortest.Timeout()})
	events := runExecute(t, e, "", minimalQuest())
	failed, ok := terminalEvent(events).(executor.FailedEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want FailedEvent", terminalEvent(events))
	}
	// Reason format changed from "opencode exited with code %d" to the
	// cliexec convention, while preserving stderr in the reason.
	if !strings.Contains(failed.Reason, "exited with error") || !strings.Contains(failed.Reason, "failed-stderr") {
		t.Fatalf("reason = %q, want cliexec exit-error shape with stderr", failed.Reason)
	}
	if len(failed.Evidence) != 2 {
		t.Fatalf("evidence count = %d, want 2: %+v", len(failed.Evidence), failed.Evidence)
	}
	if failed.Evidence[0].Type != executor.EvidenceTypeOutput ||
		!strings.Contains(failed.Evidence[0].Content, "failed-stdout") ||
		failed.Evidence[0].Source != "opencode" {
		t.Fatalf("stdout evidence = %+v, want output from script", failed.Evidence[0])
	}
	if failed.Evidence[1].Type != executor.EvidenceTypeLogs ||
		!strings.Contains(failed.Evidence[1].Content, "failed-stderr") ||
		failed.Evidence[1].Source != "opencode" {
		t.Fatalf("stderr evidence = %+v, want logs from script", failed.Evidence[1])
	}
}

func TestExecute_MissingBinaryFailedEvent(t *testing.T) {
	e := NewExecutor(Config{
		BinaryPath: "/nonexistent/opencode-binary-that-should-not-exist",
		Timeout:    executortest.Timeout(),
	})

	events := runExecute(t, e, "", minimalQuest())
	failed, ok := terminalEvent(events).(executor.FailedEvent)
	if !ok {
		t.Fatalf("terminal event = %T, want FailedEvent", terminalEvent(events))
	}
	// Missing-binary failures now use cliexec's start-error reason shape.
	if !strings.Contains(failed.Reason, "failed to start") {
		t.Fatalf("reason = %q, want failed-to-start shape", failed.Reason)
	}
}

// TestExecutor_DoesNotWriteEngineStdoutToOsStdout is a protocol-integrity
// test, not a style preference. The in-process recipe is registered ONLY for
// builtins.SurfaceInProcess, which is the host single-shot dispatch surface — and
// there os.Stdout IS the JSON-RPC transport. Teeing the engine's stdout to
// it interleaves raw engine text between JSON-RPC frames.
//
// Measured on the real binary via the sibling pi adapter, which carried the
// identical line: a raw opencode invocation produced an MCP stdio stream
// whose second line was the
// engine's own answer rather than a JSON-RPC message.
//
// The engine's output must still reach the operator, so the test asserts
// both arms: absent from stdout, present on stderr, and still captured as
// evidence.
func TestExecutor_DoesNotWriteEngineStdoutToOsStdout(t *testing.T) {
	skipWindows(t)

	const sentinel = "engine-stdout-sentinel-8822"
	dir := t.TempDir()
	binary := filepath.Join(dir, "mock-opencode")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat > /dev/null\necho "+sentinel+"\n"), 0o755); err != nil {
		t.Fatalf("writing mock pi: %v", err)
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stderr pipe: %v", err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	restore := func() { os.Stdout, os.Stderr = origOut, origErr }
	defer restore()

	e := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})
	ch, chErr := e.Execute(context.Background(), "", &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Description: "d"},
	})
	if chErr != nil {
		restore()
		t.Fatalf("Execute: %v", chErr)
	}
	var complete *executor.CompleteEvent
	for ev := range ch {
		if c, ok := ev.(executor.CompleteEvent); ok {
			complete = &c
		}
	}

	_ = outW.Close()
	_ = errW.Close()
	restore()

	stdout := readAll(t, outR)
	stderr := readAll(t, errR)

	if strings.Contains(stdout, sentinel) {
		t.Errorf("engine stdout reached os.Stdout, corrupting the MCP JSON-RPC stream; got: %q", stdout)
	}
	if !strings.Contains(stderr, sentinel) {
		t.Errorf("engine output must still reach the operator on stderr; stderr = %q", stderr)
	}
	if complete == nil || len(complete.Evidence) == 0 {
		t.Fatal("expected a CompleteEvent carrying evidence")
	}
	if !strings.Contains(complete.Evidence[0].Content, sentinel) {
		t.Errorf("engine output missing from evidence; got: %q", complete.Evidence[0].Content)
	}
}

func readAll(t *testing.T, r *os.File) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("reading captured stream: %v", err)
	}
	return string(b)
}
