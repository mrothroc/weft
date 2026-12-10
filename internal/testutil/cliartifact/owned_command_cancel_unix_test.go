//go:build unix

package cliartifact

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"wefthq.dev/weft/core/execproc"
)

func testOwnedCommandCancelConfiguration(t *testing.T) {
	t.Helper()
	source, err := os.ReadFile("owner_command.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), "execproc.ConfigureCommand(cmd)") {
		t.Fatal("owned command is missing shared group cancellation")
	}
	if !strings.Contains(string(source), "cmd.WaitDelay = execproc.StdioWaitDelay") {
		t.Fatal("owned command is missing bounded pipe drain")
	}
	if !strings.Contains(string(source), "return configureOwnedGoCommand(cmd)") {
		t.Fatal("owned selector bypasses the configured command constructor")
	}
	cmd := configureOwnedGoCommand(exec.CommandContext(context.Background(), "/not-executed/captured/go", "test", "-c"))
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.SysProcAttr.Pgid != 0 {
		t.Fatal("owned command must lead its own process group")
	}
	if cmd.Cancel == nil {
		t.Fatal("owned command requires group cancellation")
	}
	if cmd.WaitDelay != execproc.StdioWaitDelay {
		t.Fatalf("owned command pipe bound: %s", cmd.WaitDelay)
	}
	if !strings.Contains(string(source), "return exec.Command(s.program.path, args...)") {
		t.Fatal("nil-context command semantics changed")
	}

	// Real Go must inherit the shim group; SIGKILL cannot be forwarded by a
	// dying shim, and another Setpgid here would split the cancellation tree.
	shim, err := os.ReadFile("context_owner.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shim), "exec.Command(compiler.path, args...)") || strings.Contains(string(shim), "execproc.ConfigureCommand(cmd)") || strings.Contains(string(shim), "Setpgid") {
		t.Fatal("real Go must inherit the owner's group")
	}
}
