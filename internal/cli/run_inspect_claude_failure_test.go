//go:build darwin || linux

package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/claude"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// TestRunInspectShowsClaudeEngineFailure drives a classified claude engine
// failure (a provider authentication rejection) through a real ad hoc dispatch
// and then reads it back through `weft run inspect`. It is the CLI-path
// counterpart to TestClaudeClassifiedStreamFailureRetainsEngineExit: the
// executor's diagnostic must survive finalization into the ad hoc terminal
// record, not merely exist on the in-process FailedEvent.
func TestRunInspectShowsClaudeEngineFailure(t *testing.T) {
	root, _, _, adhoc, deps := cliWorkflowFixture(t)

	binary := filepath.Join(t.TempDir(), "claude")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
if [ "${1:-}" = auth ] && [ "${2:-}" = status ]; then
  echo 'not-json'
  exit 1
fi
while IFS= read -r line; do :; done
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"Not logged in"}]},"error":"authentication_failed","is_api_error_message":true}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Not logged in"}'
echo "fixture claude stderr diagnostic" >&2
exit 1
`)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("claude", claude.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "claude", Adapter: "claude", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	installCLIFixtureTool(t, deps)

	var output bytes.Buffer
	tasksDispatchCmd.SetOut(&output)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "claude", "--root", root})
	err := tasksDispatchCmd.Execute()
	var dispatchErr *DispatchExitError
	if !errors.As(err, &dispatchErr) || dispatchErr.Outcome != "engine_unauthenticated" {
		t.Fatalf("expected an unauthenticated dispatch outcome, got %v\n%s", err, output.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var runID string
	if err := db.QueryRowContext(t.Context(), "SELECT run_id FROM adhoc_operations WHERE kind='fail' AND state='confirmed' ORDER BY attempt DESC LIMIT 1").Scan(&runID); err != nil {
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
		t.Fatalf("run inspect retained no claude engine failure: %s", inspect.String())
	}
	if report.Diagnostic.Reason != coreexecutor.EngineUnauthenticated {
		t.Errorf("diagnostic reason = %q, want %q", report.Diagnostic.Reason, coreexecutor.EngineUnauthenticated)
	}
	if !strings.Contains(report.Diagnostic.Message, "fixture claude stderr diagnostic") {
		t.Errorf("diagnostic message = %q, want the engine stderr tail", report.Diagnostic.Message)
	}
	if !strings.Contains(report.Diagnostic.Message, coreexecutor.EvidenceProviderAuth) {
		t.Errorf("diagnostic message = %q, want the %q classification", report.Diagnostic.Message, coreexecutor.EvidenceProviderAuth)
	}
}
