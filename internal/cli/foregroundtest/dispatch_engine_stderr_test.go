//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/pi"
)

func TestAdhocDispatchRetainsRedactedEngineStderrTail(t *testing.T) {
	root, _, _, adhoc, deps := cliWorkflowFixture(t)
	const secret = "synthetic-executor-diagnostic-secret"
	t.Setenv("WEFT_API_KEY", secret)

	binary := filepath.Join(t.TempDir(), "pig")
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
while IFS= read -r line; do :; done
printf 'fixture stdout only\n'
{
	printf 'fixture stderr head\n'
	printf '%8192s\n' ' '
	printf '%s\n' 'fixture stderr tail diagnostic key=`+secret+`'
} >&2
exit 7
`)
	registry := executor.NewExecutorRegistry()
	registry.RegisterAdapter("pi", pi.NewAdapterFactory(func(string) (string, error) { return binary, nil }))
	if err := registry.LoadFromConfig([]executor.ExecutorConfig{{Name: "pig", Adapter: "pi", BinaryPath: binary, MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	adhoc.EngineFactory = runcomposition.EngineFactoryFromRegistry(registry)
	installCLIFixtureTool(t, deps)

	var output bytes.Buffer
	tasksDispatchCmd.SetOut(&output)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "pig", "--root", root})
	err := tasksDispatchCmd.Execute()
	var dispatchErr *cli.DispatchExitError
	if !errors.As(err, &dispatchErr) || dispatchErr.Outcome != "failed" || !strings.Contains(output.String(), "provider_terminal=confirmed") {
		t.Fatalf("expected a confirmed failure, got %v\n%s", err, output.String())
	}

	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err := db.QueryRowContext(t.Context(), "SELECT payload FROM adhoc_operations WHERE kind='fail' AND state='confirmed'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Value struct {
			Reason string `json:"reason"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for _, view := range []struct{ name, text string }{
		{"persisted terminal record", stored.Value.Reason},
		{"ad hoc result", output.String()},
	} {
		if !strings.Contains(view.text, "fixture stderr tail diagnostic") {
			t.Errorf("%s omits the engine stderr tail", view.name)
		}
		if strings.Contains(view.text, secret) {
			t.Errorf("%s contains the unredacted fixture credential", view.name)
		}
		if strings.Contains(view.text, "fixture stderr head") || strings.Contains(view.text, "fixture stdout only") || len(view.text) >= 8192 {
			t.Errorf("%s contains output outside the bounded stderr tail", view.name)
		}
	}
}
