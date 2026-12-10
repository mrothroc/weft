//go:build unix

package cliartifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

// R25 teardown-allowance ruling: deadlines stay fixed; only this exact
// cancellation allowance is accepted. A floor activation is never equivalent.
func bR25EngineBounds(limit time.Duration) error {
	if err := bR25CheckEngineAllowance(execproc.EngineTerminationGrace, execproc.StdioWaitDelay, execproc.CLIWaitDelay); err != nil {
		return fmt.Errorf("%w (deadline=%s)", err, limit)
	}
	return nil
}
func bR25CheckEngineAllowance(grace, wait, cliWait time.Duration) error {
	if wait <= grace {
		return fmt.Errorf("r25_refused: CLIWaitDelay floor triggered: grace=%s WaitDelay=%s floor=%s allowance=%s", grace, wait, cliWait, grace+cliWait)
	}
	allowance := grace + wait
	if allowance != 4*time.Second || grace != time.Second || wait != 3*time.Second {
		return fmt.Errorf("r25_refused: engine allowance drift: grace=%s WaitDelay=%s allowance=%s; expected 1s + 3s = 4s", grace, wait, allowance)
	}
	return nil
}

// Coordinator-only, using the accepted R25 teardown allowance. This explicit refusal probe
// is the sole permitted late Cancel: it must return ErrProcessDone, never signal.
func testBR25ReapedRefusal(t *testing.T) {
	if err := bR25EngineBounds(shimExecHangGuard); err != nil {
		t.Fatal(err)
	}
	a := bNewAdmission(t, "main")
	a = bCompile(t, a, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, map[string][]byte{"tools/cli-test-build-context/main.go": bGuardianSource(a.Pool, "@record"), "tools/cli-test-build-context/p2_fixture_entry_guard.go": a.Guard})
	a.Limit = shimExecHangGuard
	a.ExecAdmission = bR25ReapedExecAdmission
	if err := a.check(false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), a.Limit)
	defer cancel()
	collector := &bR25Collector{}
	ctx = execproc.WithProcessIdentityProbe(ctx, procidentity.ExecutionProbe{})
	ctx = execproc.WithProcessEvidenceCollector(ctx, collector)
	cmd := exec.CommandContext(ctx, a.Binary)
	execproc.ConfigureCommand(cmd, execproc.EngineTermination)
	cmd.WaitDelay = execproc.StdioWaitDelay
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("BLOCKED: R25 exec-admission hang guard expired after %s: %v", a.Limit, err)
		}
		t.Fatal(err)
	}
	if err := execproc.WaitObserved(ctx, cmd); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("BLOCKED: R25 exec-admission hang guard expired after %s: %v", a.Limit, err)
		}
		t.Fatal(err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("BLOCKED: R25 exec-admission hang guard expired after %s: %v", a.Limit, ctx.Err())
	}
	if cmd.ProcessState == nil {
		t.Fatal("r25_refused: command not reaped")
	}
	err := cmd.Cancel()
	if !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("r25_refused: late Cancel did not refuse: %v", err)
	}
	refusal := err.Error()
	if err = bR25CheckDrain(collector.evidence, true, true); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(struct {
		Name, GuardedRefusal string
		Drain                *execproc.ProcessEvidence
	}{"r25_reaped_refusal", refusal, collector.evidence})
	t.Log("R25_REAPED_REFUSAL " + string(raw))
}
