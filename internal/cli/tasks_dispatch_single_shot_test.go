package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"wefthq.dev/weft/internal/mcp"
)

// Exercise the registered command without booting a provider or executing an
// engine. A valid foreground request may refuse an unconfigured source, but it
// must be recognized and must never reach the legacy pool adapter.
func TestSingleShotDispatchPlacementSyntax(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"task", []string{"fixture-task", "--placement", "adhoc", "--executor", "pi"}},
		{"prompt", []string{"--placement=adhoc", "--prompt", "fixture investigation", "--executor", "pi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := singleShotCommandFixture(t)
			pool := &singleShotPoolTripwire{}
			previous := tasksDispatchInvokerFactory
			tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return pool, nil }
			t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
			args := append(append([]string(nil), tc.args...), "--root", t.TempDir())
			tasksDispatchCmd.SetArgs(args)
			err := tasksDispatchCmd.Execute()
			if err != nil && strings.Contains(err.Error(), "unknown flag") {
				t.Errorf("registered foreground syntax was not recognized: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "--project-id is required") {
				t.Errorf("taskless foreground prompt incorrectly requires task creation: %v", err)
			}
			if pool.calls != 0 {
				t.Errorf("foreground request reached legacy pool adapter %d times", pool.calls)
			}
			if err == nil {
				t.Errorf("unconfigured source unexpectedly succeeded: %s", out.String())
			}
		})
	}
}

func TestSingleShotDispatchHelpContract(t *testing.T) {
	singleShotCommandFixture(t)
	help := tasksDispatchCmd.Long + "\n" + tasksDispatchCmd.UsageString()
	for _, required := range []string{
		"--placement", "pool", "adhoc", "foreground", "--executor", "--model",
		"--prompt", "--workflow", "--root", "project for a pool prompt dispatch",
		"outcome=", "completed", "gate_refused", "escalated", "interrupted",
		"failed", "execution_timeout", "lease_lost", "recovery_required",
		"delivery_unconfirmed", "130", "unassigned",
	} {
		if !strings.Contains(help, required) {
			t.Errorf("dispatch help omits %q", required)
		}
	}
}

type singleShotPoolTripwire struct{ calls int }

func (p *singleShotPoolTripwire) DispatchTask(context.Context, mcp.DispatchParams) (string, error) {
	p.calls++
	return "", errors.New("foreground request incorrectly entered pool")
}

func isolateSingleShotRuntime(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_DB", "")
	t.Setenv("WEFT_API_KEY", "")
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
}

func singleShotCommandFixture(t *testing.T) *bytes.Buffer {
	t.Helper()
	isolateSingleShotRuntime(t)
	previousContext := tasksDispatchCmd.Context()
	previousOut, previousErr := tasksDispatchCmd.OutOrStdout(), tasksDispatchCmd.ErrOrStderr()
	tasksDispatchCmd.Flags().VisitAll(func(flag *pflag.Flag) {
		value, changed := flag.Value.String(), flag.Changed
		t.Cleanup(func() {
			if err := flag.Value.Set(value); err != nil {
				t.Error(err)
			}
			flag.Changed = changed
		})
		if err := flag.Value.Set(flag.DefValue); err != nil {
			t.Fatal(err)
		}
		flag.Changed = false
	})
	out := &bytes.Buffer{}
	tasksDispatchCmd.SetContext(t.Context())
	tasksDispatchCmd.SetOut(out)
	tasksDispatchCmd.SetErr(out)
	t.Cleanup(func() {
		tasksDispatchCmd.SetArgs(nil)
		tasksDispatchCmd.SetContext(previousContext)
		tasksDispatchCmd.SetOut(previousOut)
		tasksDispatchCmd.SetErr(previousErr)
	})
	return out
}
