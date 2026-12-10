package pi

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// TestWorkerAdapter_ArgShape pins the canonical worker arg order:
//
//	--mode json [--approve] [--model <pattern>] -- <prompt>
//
// The fake reports the exact argv it received as its assistant answer.
func TestWorkerAdapter_ArgShape(t *testing.T) {
	echoPath := workerOutputScript(t, `"$*"`)
	a := NewWorkerAdapter(WorkerConfig{
		Binary:          echoPath,
		Model:           "fixture/model",
		SkipPermissions: true,
		Verbosity:       executor.VerbosityQuiet,
	})

	out := captureFinalEvidence(t, a, "")
	want := "--mode json --approve --model fixture/model -- test"
	if !strings.Contains(out, want) {
		t.Errorf("pi arg order wrong; want substring %q, got: %s", want, out)
	}
}

// TestWorkerAdapter_ModelPassedVerbatim is the pi-specific counterpart to
// opencode's provider-prefix test, asserting the OPPOSITE behaviour and
// saying why. pi resolves bare patterns and `:<thinking>` suffixes through
// its own catalog, so any rewriting here would break documented usage
// (`pi --model sample:high`). This test fails if someone copies opencode's
// applyProviderPrefix into this package.
func TestWorkerAdapter_ModelPassedVerbatim(t *testing.T) {
	echoPath := workerOutputScript(t, `"$*"`)
	for _, model := range []string{"sample", "sample:high", "fixture/large", "fixture/small"} {
		t.Run(model, func(t *testing.T) {
			a := NewWorkerAdapter(WorkerConfig{
				Binary:    echoPath,
				Model:     model,
				Verbosity: executor.VerbosityQuiet,
			})
			out := captureFinalEvidence(t, a, "")
			if !strings.Contains(out, "--model "+model+" --") {
				t.Errorf("model %q was rewritten; got: %s", model, out)
			}
			if strings.Contains(out, "pi/") {
				t.Errorf("a provider prefix was applied to %q; got: %s", model, out)
			}
		})
	}
}

// TestWorkerAdapter_EmptyModelOmitsFlag verifies no `--model` is emitted
// when the config carries none, so pi falls back to its configured default.
func TestWorkerAdapter_EmptyModelOmitsFlag(t *testing.T) {
	echoPath := workerOutputScript(t, `"$*"`)
	a := NewWorkerAdapter(WorkerConfig{Binary: echoPath, Verbosity: executor.VerbosityQuiet})
	out := captureFinalEvidence(t, a, "")
	if strings.Contains(out, "--model") {
		t.Errorf("empty model should omit --model; got: %s", out)
	}
	if !strings.Contains(out, "--mode json -- test") {
		t.Errorf("expected `--mode json -- <prompt>` shape; got: %s", out)
	}
}

// TestWorkerAdapter_SkipPermissionsTogglesApprove pins both arms of the
// SkipPermissions mapping. pi ships no tool-permission prompt; `--approve`
// trusts project-local files (skills, extensions, .pi/settings.json) for
// the run, which is the nearest analog and is opt-in.
func TestWorkerAdapter_SkipPermissionsTogglesApprove(t *testing.T) {
	echoPath := workerOutputScript(t, `"$*"`)
	for _, tc := range []struct {
		name string
		skip bool
		want bool
	}{
		{"skipPermissions=true adds --approve", true, true},
		{"skipPermissions=false omits --approve", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewWorkerAdapter(WorkerConfig{
				Binary:          echoPath,
				SkipPermissions: tc.skip,
				Verbosity:       executor.VerbosityQuiet,
			})
			out := captureFinalEvidence(t, a, "")
			if got := strings.Contains(out, "--approve"); got != tc.want {
				t.Errorf("--approve present = %v, want %v; got: %s", got, tc.want, out)
			}
		})
	}
}

// TestWorkerAdapter_DashDashSeparatorProtectsDashPrompt is the reason the
// trailing `--` exists. A task description beginning with `-` must reach pi
// as a message, not as a flag. The assertion is on the ORDER — `--`
// immediately before the prompt — because that is the only position where
// the separator does its job.
func TestWorkerAdapter_DashDashSeparatorProtectsDashPrompt(t *testing.T) {
	echoPath := workerOutputScript(t, `"$*"`)
	a := NewWorkerAdapter(WorkerConfig{
		Binary:    echoPath,
		Model:     "sample",
		Verbosity: executor.VerbosityQuiet,
	})
	quest := &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: "t-dash", Description: "--version"},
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
	if !strings.Contains(out, "--model sample -- --version") {
		t.Errorf("`--` must sit immediately before the prompt; got: %s", out)
	}
}

// TestWorkerAdapter_WorkspaceIsSubprocessCwd is the load-bearing pi test.
// pi has NO workspace flag, so the ONLY thing that puts it in the lease's
// worktree is the subprocess cwd. Asserting on args would prove nothing
// here — the test runs `pwd` and reads what the child actually saw.
func TestWorkerAdapter_WorkspaceIsSubprocessCwd(t *testing.T) {
	a := NewWorkerAdapter(WorkerConfig{Binary: pwdScript(t), Verbosity: executor.VerbosityQuiet})

	wsA := t.TempDir()
	wsB := t.TempDir()
	if wsA == wsB {
		t.Fatal("expected distinct temp dirs")
	}

	gotA := strings.TrimSpace(captureFinalEvidence(t, a, wsA))
	if !sameDir(t, gotA, wsA) {
		t.Errorf("first call: subprocess cwd = %q, want %q", gotA, wsA)
	}

	// Same adapter instance, different workspace: no mutable state may
	// carry the first workspace into the second lease.
	gotB := strings.TrimSpace(captureFinalEvidence(t, a, wsB))
	if !sameDir(t, gotB, wsB) {
		t.Errorf("second call: subprocess cwd = %q, want %q", gotB, wsB)
	}
	if sameDir(t, gotB, wsA) {
		t.Errorf("stale workspace %s leaked into the second call: %s", wsA, gotB)
	}
}

// TestWorkerAdapter_EmptyWorkspaceInheritsCwd documents the ad-hoc
// direct adapter compatibility path: an empty workspace is not an error, the child simply
// inherits the parent's cwd.
func TestWorkerAdapter_EmptyWorkspaceInheritsCwd(t *testing.T) {
	parent, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	a := NewWorkerAdapter(WorkerConfig{Binary: pwdScript(t), Verbosity: executor.VerbosityQuiet})
	got := strings.TrimSpace(captureFinalEvidence(t, a, ""))
	if !sameDir(t, got, parent) {
		t.Errorf("empty workspace: subprocess cwd = %q, want inherited %q", got, parent)
	}
}

func pwdScript(t *testing.T) string {
	t.Helper()
	return workerOutputScript(t, `"$(pwd)"`)
}

func workerOutputScript(t *testing.T, expression string) string {
	t.Helper()
	skipWindows(t)
	path := filepath.Join(t.TempDir(), "mock-pi")
	// The test arguments and temporary paths here contain no JSON syntax.
	script := "#!/bin/sh\n" + executortest.PiStreamScript(executortest.PiHeader) +
		`printf '{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[{"type":"text","text":"%s"}]}}
' ` + expression + "\n" +
		executortest.PiStreamScript(executortest.PiSettled)
	executortest.WriteFakeEngine(t, path, script)
	return path
}

// sameDir compares two directory paths after resolving symlinks, because
// macOS hands out /var/... temp dirs that resolve to /private/var/....
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return ra == rb
}

// captureFinalEvidence runs the adapter once with the given workspace and
// returns the stdout content of its CompleteEvent.Evidence[0].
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
	var asked string
	stub := func(file string) (string, error) {
		asked = file
		return "/stub/pi", nil
	}
	factory := NewWorkerAdapterFactory(true, executor.VerbosityQuiet, stub)
	got, err := factory(iexecutor.ExecutorConfig{Name: "pi", Adapter: "pi", Model: "sample:high"})
	if err != nil {
		t.Fatalf("factory: %v", err)
	}
	if asked != "pi" {
		t.Errorf("lookPath called with %q, want pi", asked)
	}
	wa, ok := got.(*WorkerAdapter)
	if !ok {
		t.Fatalf("executor type = %T, want *WorkerAdapter", got)
	}
	if wa.cfg.Binary != "/stub/pi" {
		t.Errorf("Binary = %q, want /stub/pi", wa.cfg.Binary)
	}
	if wa.cfg.Model != "sample:high" {
		t.Errorf("Model = %q, want sample:high", wa.cfg.Model)
	}
	if !wa.cfg.SkipPermissions {
		t.Error("SkipPermissions = false, want true")
	}
	if wa.cfg.Timeout != 0 {
		t.Errorf("Timeout = %v, want parent-only default", wa.cfg.Timeout)
	}
	if got, want := wa.ConfiguredModel(), "sample:high"; got != want {
		t.Errorf("ConfiguredModel() = %q, want %q", got, want)
	}

	missing := func(string) (string, error) { return "", errors.New("not found") }
	if _, err := NewWorkerAdapterFactory(false, executor.VerbosityDefault, missing)(iexecutor.ExecutorConfig{Name: "pi", Adapter: "pi"}); err == nil {
		t.Fatal("expected error when pi binary is not on PATH")
	}
}

// keep bytes imported for parity with sibling adapter tests that assert on
// raw output; used here to guard against a nil evidence body.
var _ = bytes.Contains
