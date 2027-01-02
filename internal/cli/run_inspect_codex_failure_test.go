//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestRunInspectShowsCodexEngineFailure drives a codex engine failure through a
// real ad hoc dispatch and then reads it back through `weft run inspect`. It is
// the CLI-path counterpart to TestCodexNonzeroExitRetainsEngineFailure: the
// executor's diagnostic must survive finalization into the ad hoc terminal
// record, not merely exist on the in-process FailedEvent.
func TestRunInspectShowsCodexEngineFailure(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "codex")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
while IFS= read -r line; do :; done
echo "fixture codex stderr diagnostic" >&2
exit 3
`)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("codex", codex.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "codex", Adapter: "codex", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	_, _, d := dispatchAndInspectCrash(t, runcomposition.EngineFactoryFromRegistry(registry))
	if !strings.Contains(d.Message, "fixture codex stderr diagnostic") {
		t.Errorf("diagnostic message = %q, want the engine stderr tail", d.Message)
	}
}

type capturedCrash struct{ result execproc.Result }

func (e capturedCrash) Execute(context.Context, coreexecutor.TaskLease, *coreexecutor.Workspace) (gate.StageOutput, error) {
	exit, _ := cliexec.BuildEngineExit(cliexec.NewDiagnostic("fixture", ""), e.result, coreexecutor.EscalationReasonEngineCrash, "", true)
	return gate.StageOutput{}, exit
}

func TestRunInspectRedactsEngineCrashStreams(t *testing.T) {
	// The stdout token ends in the first byte of an inventory credential.
	// Exercise that overlap independently of credentials admitted by earlier tests.
	if err := redaction.Issued.Admit("overlapping-fixture-credential"); err != nil {
		t.Fatal(err)
	}
	const secret = "sk-1234567890abcdefghijkl"
	const other = "sk-9876543210zyxwvutsrqpo"
	for _, tc := range []struct{ name, stderr, want string }{
		{"mixed", "rejected " + secret + "\nWarning: custom model", "rejected " + redaction.Marker + " | Warning: custom model"},
		{"warning", "Warning: " + secret, "Warning: " + redaction.Marker + " | stdout: denied " + redaction.Marker},
		{"empty", "", "stdout: denied " + redaction.Marker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := capturedCrash{execproc.Result{
				Class: execproc.ExitError, ExitCode: 3, Err: errors.New("exit status 3"),
				Stderr: tc.stderr, Stdout: "denied " + other,
			}}
			line, views, d := dispatchAndInspectCrash(t, func(string) (coreexecutor.RuntimeEngine, error) { return engine, nil })
			want := "exit=3 " + tc.want
			for _, view := range views {
				if strings.Contains(view, "abcdefghijkl") || strings.Contains(view, "zyxwvutsrqpo") {
					t.Fatal("credential leaked")
				}
			}
			if d.Message != want {
				t.Errorf("retained message = %q, want %q", d.Message, want)
			}
			if line != `engine_failure reason="ENGINE_CRASH" stderr_tail="`+want+`" stderr_truncated=false` {
				t.Errorf("incorrect terminal line %q", line)
			}
		})
	}
}

func dispatchAndInspectCrash(t *testing.T, factory func(string) (coreexecutor.RuntimeEngine, error)) (string, []string, *coreexecutor.FailureDiagnostic) {
	t.Helper()
	root, _, _, adhoc, deps := cliWorkflowFixture(t)
	adhoc.EngineFactory = factory
	installCLIFixtureTool(t, deps)

	var output bytes.Buffer
	tasksDispatchCmd.SetOut(&output)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "codex", "--root", root})
	err := tasksDispatchCmd.Execute()
	var dispatchErr *DispatchExitError
	if !errors.As(err, &dispatchErr) || dispatchErr.Outcome != "failed" {
		t.Fatalf("expected a failed dispatch, got %v\n%s", err, output.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var runID string
	var payload []byte
	if err := db.QueryRowContext(t.Context(), "SELECT run_id,payload FROM adhoc_operations WHERE kind='fail' AND state='confirmed' ORDER BY attempt DESC LIMIT 1").Scan(&runID, &payload); err != nil {
		t.Fatalf("read retained ad hoc failure: %v", err)
	}

	var inspect bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&inspect)
	cmd.Flags().String("root", root, "")
	cmd.Flags().String("run-id", runID, "")
	if err := runInspect(cmd, nil, runtimepath.CaptureProcess()); err != nil {
		t.Fatalf("run inspect refused the run: %v", err)
	}
	var report struct {
		RunID             string                          `json:"run_id"`
		TerminalConfirmed bool                            `json:"terminal_confirmed"`
		Diagnostic        *coreexecutor.FailureDiagnostic `json:"diagnostic"`
	}
	if err := json.Unmarshal(inspect.Bytes(), &report); err != nil {
		t.Fatalf("decode %q: %v", inspect.String(), err)
	}
	if report.RunID != runID || !report.TerminalConfirmed || report.Diagnostic == nil {
		t.Fatalf("run inspect retained no codex engine failure: %s", inspect.String())
	}
	if report.Diagnostic.Reason != coreexecutor.EscalationReasonEngineCrash {
		t.Errorf("diagnostic reason = %q, want %q", report.Diagnostic.Reason, coreexecutor.EscalationReasonEngineCrash)
	}
	var lines []string
	for line := range strings.SplitSeq(output.String(), "\n") {
		if strings.HasPrefix(line, "engine_failure ") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("expected one engine failure line, got %d", len(lines))
	}
	retained, err := adhoclease.InspectTerminal(t.Context(), filepath.Join(root, ".weft", "daemon.db"), runID)
	if err != nil || retained.Diagnostic == nil || *retained.Diagnostic != *report.Diagnostic {
		t.Fatal("inspection disagrees with confirmed diagnostic")
	}
	views := []string{lines[0], string(payload), inspect.String()}
	inspect.Reset()
	cmd.Flags().String("output-format", "text", "")
	if err := runInspect(cmd, nil, runtimepath.CaptureProcess()); err != nil {
		t.Fatal(err)
	}
	return lines[0], append(views, inspect.String()), report.Diagnostic
}
