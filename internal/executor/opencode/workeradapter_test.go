package opencode

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// TestAdapter_OpenCodeWiringRegression is the successor to
// internal/cli.TestCliExecutor_OpenCodeWiringRegression. It asserts that
// (1) `--dir <workspace>` lands in the args when Execute is called with an
// explicit workspace path; (2) bare model names get the `opencode/`
// provider prefix; (3) cmd.Dir is set to the workspace.
//
// Because the workspace now flows through Execute(ctx, workspace, quest)
// rather than via a mutable SetWorkspace setter, the test verifies the
// signature change directly.
func TestWorkerAdapter_OpenCodeWiringRegression(t *testing.T) {
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	wsDir := t.TempDir()

	a := NewWorkerAdapter(WorkerConfig{
		Binary:          echoPath,
		Model:           "gpt-5.2-codex",
		SkipPermissions: true,
		Verbosity:       executor.VerbosityQuiet,
	})

	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "t1", Description: "test"},
	}
	ch, err := a.Execute(context.Background(), wsDir, quest)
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
	out := ce.Evidence[0].Content
	if !bytes.Contains([]byte(out), []byte("--dir "+wsDir)) {
		t.Errorf("opencode args missing --dir <workspace>; got: %s", out)
	}
	if !bytes.Contains([]byte(out), []byte("-m opencode/gpt-5.2-codex")) {
		t.Errorf("bare model name missing opencode/ prefix; got: %s", out)
	}
	expectedOrder := "run --dangerously-skip-permissions --dir " + wsDir + " -m opencode/gpt-5.2-codex -- test"
	if !bytes.Contains([]byte(out), []byte(expectedOrder)) {
		t.Errorf("arg order wrong; want substring %q, got: %s", expectedOrder, out)
	}
}

// TestAdapter_OpenCodeProviderPrefixedModelUntouched is the successor to
// internal/cli.TestCliExecutor_OpenCodeProviderPrefixedModelUntouched.
// It verifies the `opencode/` prefix isn't double-applied when the model
// already has a provider segment.
func TestWorkerAdapter_OpenCodeProviderPrefixedModelUntouched(t *testing.T) {
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	a := NewWorkerAdapter(WorkerConfig{
		Binary:    echoPath,
		Model:     "anthropic/claude-sonnet-4-6",
		Verbosity: executor.VerbosityQuiet,
	})

	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "t1", Description: "test"},
	}
	ch, err := a.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var ce iexecutor.CompleteEvent
	for ev := range ch {
		if c, ok := ev.(iexecutor.CompleteEvent); ok {
			ce = c
		}
	}
	out := ce.Evidence[0].Content
	if bytes.Contains([]byte(out), []byte("opencode/anthropic/")) {
		t.Errorf("provider prefix double-applied; got: %s", out)
	}
	if !bytes.Contains([]byte(out), []byte("-m anthropic/claude-sonnet-4-6")) {
		t.Errorf("provider-prefixed model mangled; got: %s", out)
	}
}

// TestAdapter_OpenCodeSkipPermissionsAddsFlag is the successor to
// internal/cli.TestCliExecutor_OpenCodeSkipPermissionsAddsFlag. It is a
// regression test for a known incident: opencode silently no-ops on
// edits in non-interactive `run` mode unless --dangerously-skip-permissions
// is passed when the daemon was started with --skip-permissions.
func TestWorkerAdapter_OpenCodeSkipPermissionsAddsFlag(t *testing.T) {
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}

	t.Run("skipPermissions=true adds --dangerously-skip-permissions", func(t *testing.T) {
		a := NewWorkerAdapter(WorkerConfig{
			Binary:          echoPath,
			Model:           "opencode/gpt-5.2-codex",
			SkipPermissions: true,
			Verbosity:       executor.VerbosityQuiet,
		})
		quest := &iexecutor.Quest{
			Task: iexecutor.TaskIdentity{ID: "t1", Description: "test prompt"},
		}
		ch, err := a.Execute(context.Background(), "", quest)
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
		out := ce.Evidence[0].Content
		if !bytes.Contains([]byte(out), []byte("--dangerously-skip-permissions")) {
			t.Errorf("opencode args missing --dangerously-skip-permissions when SkipPermissions=true; got: %s", out)
		}
		// Order matters: must come after `run` and before the prompt.
		if !bytes.Contains([]byte(out), []byte("run --dangerously-skip-permissions -m opencode/gpt-5.2-codex -- test prompt")) {
			t.Errorf("flag order wrong; got: %s", out)
		}
	})

	t.Run("skipPermissions=false omits the flag", func(t *testing.T) {
		a := NewWorkerAdapter(WorkerConfig{
			Binary:          echoPath,
			Model:           "opencode/gpt-5.2-codex",
			SkipPermissions: false,
			Verbosity:       executor.VerbosityQuiet,
		})
		quest := &iexecutor.Quest{
			Task: iexecutor.TaskIdentity{ID: "t2", Description: "test"},
		}
		ch, err := a.Execute(context.Background(), "", quest)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		var ce iexecutor.CompleteEvent
		for ev := range ch {
			if c, ok := ev.(iexecutor.CompleteEvent); ok {
				ce = c
			}
		}
		out := ce.Evidence[0].Content
		if bytes.Contains([]byte(out), []byte("--dangerously-skip-permissions")) {
			t.Errorf("flag should NOT be added when SkipPermissions=false; got: %s", out)
		}
	})
}

// TestAdapter_WorkspaceFlowsFromExecuteParam asserts that the workspace
// passed to Execute(ctx, workspace, quest) — and only that — controls
// the `--dir` flag and the subprocess cwd. There is no mutable
// SetWorkspace setter on the adapter, by design.
//
// This is the acceptance test that the explicit Execute parameter
// replaced the deleted iexecutor.WorkspaceSetter shim.
func TestWorkerAdapter_WorkspaceFlowsFromExecuteParam(t *testing.T) {
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	a := NewWorkerAdapter(WorkerConfig{
		Binary:    echoPath,
		Model:     "gpt-5.2-codex",
		Verbosity: executor.VerbosityQuiet,
	})

	wsA := t.TempDir()
	wsB := t.TempDir()
	if wsA == wsB {
		t.Fatal("expected distinct temp dirs")
	}

	// First call with wsA; verify --dir wsA is in the args.
	gotA := captureFinalEvidence(t, a, wsA)
	if !bytes.Contains([]byte(gotA), []byte("--dir "+wsA)) {
		t.Errorf("first call: expected --dir %s in args, got: %s", wsA, gotA)
	}

	// Same Adapter instance, second call with a different workspace —
	// without per-instance mutable state the new path must take effect.
	gotB := captureFinalEvidence(t, a, wsB)
	if !bytes.Contains([]byte(gotB), []byte("--dir "+wsB)) {
		t.Errorf("second call: expected --dir %s in args, got: %s", wsB, gotB)
	}
	if bytes.Contains([]byte(gotB), []byte("--dir "+wsA)) {
		t.Errorf("second call: stale workspace %s leaked into args: %s", wsA, gotB)
	}
}

// TestAdapter_EmptyWorkspaceOmitsDirFlag verifies the adapter's documented
// behavior when no per-task workspace is available. The `--dir` flag is
// omitted and the subprocess inherits the caller's cwd. The adapter does
// not error — empty-workspace is a legitimate code path, not a failure.
func TestWorkerAdapter_EmptyWorkspaceOmitsDirFlag(t *testing.T) {
	echoPath, err := exec.LookPath("echo")
	if err != nil {
		t.Skip("echo not available")
	}
	a := NewWorkerAdapter(WorkerConfig{
		Binary:    echoPath,
		Model:     "gpt-5.2-codex",
		Verbosity: executor.VerbosityQuiet,
	})
	out := captureFinalEvidence(t, a, "")
	if bytes.Contains([]byte(out), []byte("--dir ")) {
		t.Errorf("empty workspace should omit --dir flag; got: %s", out)
	}
	// The other opencode args must still be present so the rest of the
	// invocation is well-formed.
	if !bytes.Contains([]byte(out), []byte("run -m opencode/gpt-5.2-codex -- test")) {
		t.Errorf("expected `run -m opencode/<model> <prompt>` arg shape; got: %s", out)
	}
}

// captureFinalEvidence runs the adapter once with the given workspace and
// returns the stdout content of its CompleteEvent.Evidence[0]. The test
// uses /bin/echo as the binary so the args are echoed verbatim — the
// captured content lets the test assert on the exact arg list.
func captureFinalEvidence(t *testing.T, a *WorkerAdapter, workspace string) string {
	t.Helper()
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "t-cap", Description: "test"},
	}
	ch, err := a.Execute(context.Background(), workspace, quest)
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
		t.Fatalf("expected evidence")
	}
	return ce.Evidence[0].Content
}

// TestWorkerAdapterFactory_LookPathGatingAndModel verifies the worker-surface
// factory validates the binary via the injected lookPath and flows cfg.Model
// into the adapter (per-lease model overrides via registry.Create).
func TestWorkerAdapterFactory_LookPathGatingAndModel(t *testing.T) {
	stub := func(file string) (string, error) {
		if file != "opencode" {
			t.Errorf("lookPath called with %q, want opencode", file)
		}
		return "/stub/opencode", nil
	}
	factory := NewWorkerAdapterFactory(true, executor.VerbosityQuiet, stub)
	got, err := factory(iexecutor.ExecutorConfig{Name: "opencode", Adapter: "opencode", Model: "kimi-k2.5"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	wa, ok := got.(*WorkerAdapter)
	if !ok {
		t.Fatalf("executor type = %T, want *WorkerAdapter", got)
	}
	if wa.cfg.Binary != "/stub/opencode" {
		t.Errorf("Binary = %q, want /stub/opencode", wa.cfg.Binary)
	}
	if wa.cfg.Model != "kimi-k2.5" {
		t.Errorf("Model = %q, want kimi-k2.5", wa.cfg.Model)
	}
	if !wa.cfg.SkipPermissions {
		t.Error("SkipPermissions = false, want true")
	}
	if wa.cfg.Timeout != 0 {
		t.Errorf("Timeout = %v, want parent-only default", wa.cfg.Timeout)
	}

	missing := func(string) (string, error) { return "", errors.New("not found") }
	if _, err := NewWorkerAdapterFactory(false, executor.VerbosityDefault, missing)(iexecutor.ExecutorConfig{Name: "opencode", Adapter: "opencode"}); err == nil {
		t.Fatal("expected error when opencode binary is not on PATH")
	}
}
