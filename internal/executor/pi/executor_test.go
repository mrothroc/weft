package pi

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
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

// recorder writes a mock pi that records its argv, its cwd and its stdin to
// three files, then exits 0. It is the instrument for every in-process
// assertion below: the adapter's own logging would only prove what the
// adapter INTENDED, while these files are what the child actually received.
func recorder(t *testing.T) (binary, argvFile, cwdFile, stdinFile string) {
	t.Helper()
	skipWindows(t)
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv.txt")
	cwdFile = filepath.Join(dir, "cwd.txt")
	stdinFile = filepath.Join(dir, "stdin.txt")
	binary = filepath.Join(dir, "mock-pi")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + argvFile + "\n" +
		"pwd > " + cwdFile + "\n" +
		"cat > " + stdinFile + "\n" +
		executortest.PiStreamScript(executortest.PiSuccess("done"))
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatalf("writing mock pi: %v", err)
	}
	return binary, argvFile, cwdFile, stdinFile
}

func drain(t *testing.T, e *Executor, workspace string, quest *executor.Quest) {
	t.Helper()
	ch, err := e.Execute(context.Background(), workspace, quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for range ch {
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(b)
}

// TestExecutor_JSONModeArgsAndStdinTransport pins the in-process recipe:
// `--mode json [--model M]` on argv with NO trailing positional, and the
// structured quest prompt on stdin. pi documents that JSON mode merges
// piped stdin into the initial prompt, which is what makes the
// no-positional shape valid.
func TestExecutor_JSONModeArgsAndStdinTransport(t *testing.T) {
	binary, argvFile, _, stdinFile := recorder(t)
	e := NewExecutor(Config{BinaryPath: binary, Model: "fixture:high", Timeout: executortest.Timeout()})

	quest := &executor.Quest{
		Task: executor.TaskIdentity{ID: "t1", Title: "Add pi support", Description: "wire the adapter"},
	}
	drain(t, e, "", quest)

	argv := strings.Fields(readFile(t, argvFile))
	want := []string{"--mode", "json", "--model", "fixture:high"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Errorf("argv = %v, want exactly %v", argv, want)
	}

	stdin := readFile(t, stdinFile)
	if stdin == "" {
		t.Fatal("prompt did not reach the child on stdin")
	}
	if !strings.Contains(stdin, "wire the adapter") {
		t.Errorf("structured prompt missing the task description; got: %s", stdin)
	}
}

// TestExecutor_RunnerTailRenderedOnce drives the real in-process adapter: it
// hands BuildQuestPromptBody to the CLI executor and buildSpec appends the
// runner tail once. A revision round with a deadline must reach the child with
// exactly one limits block and one review block.
func TestExecutor_RunnerTailRenderedOnce(t *testing.T) {
	binary, _, _, stdinFile := recorder(t)
	e := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})
	quest := &executor.Quest{
		Task:     executor.TaskIdentity{ID: "t1", Title: "Pace", Description: "do the work"},
		Revision: &executor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []executor.GateFinding{{Severity: "error", Message: "repair"}}},
		Limits:   executor.RunLimits{Deadline: time.Now().Add(42 * time.Minute), RevisionUsed: 1, RevisionLimit: 3},
	}
	drain(t, e, "", quest)

	stdin := readFile(t, stdinFile)
	if n := strings.Count(stdin, "## Limits"); n != 1 {
		t.Errorf("## Limits count = %d, want 1:\n%s", n, stdin)
	}
	if n := strings.Count(stdin, "BEGIN REVIEW DATA"); n != 1 {
		t.Errorf("BEGIN REVIEW DATA count = %d, want 1:\n%s", n, stdin)
	}
}

// TestExecutor_EmptyModelOmitsFlag keeps pi on its configured default when
// no model override is supplied.
func TestExecutor_EmptyModelOmitsFlag(t *testing.T) {
	binary, argvFile, _, _ := recorder(t)
	e := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})
	drain(t, e, "", &executor.Quest{Task: executor.TaskIdentity{ID: "t1", Description: "d"}})

	if got := strings.Join(strings.Fields(readFile(t, argvFile)), " "); got != "--mode json" {
		t.Errorf("argv = %q, want %q", got, "--mode json")
	}
}

// TestExecutor_RootOverrideBeatsWorkspace pins the documented workspace
// precedence: quest.Context.Extra["root"] wins over the workspace argument.
// Because pi has no workspace flag, the assertion reads the child's actual
// cwd rather than the argv.
func TestExecutor_RootOverrideBeatsWorkspace(t *testing.T) {
	binary, _, cwdFile, _ := recorder(t)
	e := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})

	lease := t.TempDir()
	override := t.TempDir()
	quest := &executor.Quest{
		Task:    executor.TaskIdentity{ID: "t1", Description: "d"},
		Context: executor.ExecutionContext{Extra: map[string]any{"root": override}},
	}
	drain(t, e, lease, quest)

	got := strings.TrimSpace(readFile(t, cwdFile))
	if !sameDir(t, got, override) {
		t.Errorf("cwd = %q, want the Extra[root] override %q", got, override)
	}
	if sameDir(t, got, lease) {
		t.Errorf("lease workspace %q won over the explicit root override", lease)
	}
}

// TestExecutor_WorkspaceUsedWhenNoOverride is the control for the test
// above: with no override the lease workspace must be the cwd. Without it,
// the precedence test would pass even if the workspace argument were
// ignored entirely.
func TestExecutor_WorkspaceUsedWhenNoOverride(t *testing.T) {
	binary, _, cwdFile, _ := recorder(t)
	e := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})

	lease := t.TempDir()
	drain(t, e, lease, &executor.Quest{Task: executor.TaskIdentity{ID: "t1", Description: "d"}})

	if got := strings.TrimSpace(readFile(t, cwdFile)); !sameDir(t, got, lease) {
		t.Errorf("cwd = %q, want the lease workspace %q", got, lease)
	}
}

// TestExecutor_Defaults pins the zero-value fallbacks NewExecutor applies.
func TestExecutor_Defaults(t *testing.T) {
	e := NewExecutor(Config{})
	if e.config.BinaryPath != "pi" {
		t.Errorf("BinaryPath = %q, want pi", e.config.BinaryPath)
	}
	if e.config.Timeout != 0 {
		t.Errorf("Timeout = %v, want parent-only default", e.config.Timeout)
	}
	if got := NewExecutor(Config{Model: "kimi"}).ConfiguredModel(); got != "kimi" {
		t.Errorf("ConfiguredModel() = %q, want kimi", got)
	}
}

// TestAdapterFactory_LookPathGatingAndModel verifies the in-process factory
// probes PATH for "pi" and flows cfg.Model into the created executor.
func TestAdapterFactory_LookPathGatingAndModel(t *testing.T) {
	var asked string
	stub := func(file string) (string, error) {
		asked = file
		return "/stub/pi", nil
	}
	got, err := NewAdapterFactory(stub)(executor.ExecutorConfig{Name: "pi", Adapter: "pi", Model: "openai/gpt-4o"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	if asked != "pi" {
		t.Errorf("lookPath called with %q, want pi", asked)
	}
	e, ok := got.(*Executor)
	if !ok {
		t.Fatalf("executor type = %T, want *Executor", got)
	}
	if e.config.BinaryPath != "/stub/pi" {
		t.Errorf("BinaryPath = %q, want the resolved /stub/pi", e.config.BinaryPath)
	}
	if e.ConfiguredModel() != "openai/gpt-4o" {
		t.Errorf("ConfiguredModel() = %q, want openai/gpt-4o", e.ConfiguredModel())
	}

	missing := func(string) (string, error) { return "", errors.New("not found") }
	_, err = NewAdapterFactory(missing)(executor.ExecutorConfig{Name: "pi", Adapter: "pi"})
	if err == nil {
		t.Fatal("expected an error when pi is not on PATH")
	}
	if !strings.Contains(err.Error(), "pi CLI not found on PATH") {
		t.Errorf("error = %v, want it to name the missing pi CLI", err)
	}
}

// TestExecutor_DoesNotWriteEngineStdoutToOsStdout is a protocol-integrity
// test, not a style preference. The in-process recipe is registered ONLY for
// builtins.SurfaceInProcess, which is the host single-shot dispatch surface — and
// there os.Stdout IS the JSON-RPC transport. Teeing the engine's stdout to
// it interleaves raw engine text between JSON-RPC frames.
//
// Measured on the real binary before this was fixed: a raw pi invocation
// produced an MCP stdio stream whose second line was the
// engine's own answer rather than a JSON-RPC message.
//
// The engine's output must still reach the operator, so the test asserts
// both arms: absent from stdout, present on stderr, and still captured as
// evidence.
func TestExecutor_DoesNotWriteEngineStdoutToOsStdout(t *testing.T) {
	skipWindows(t)

	const sentinel = "engine-stdout-sentinel-8821"
	dir := t.TempDir()
	binary := filepath.Join(dir, "mock-pi")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat > /dev/null\n"+executortest.PiStreamScript(executortest.PiSuccess(sentinel))), 0o755); err != nil {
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
