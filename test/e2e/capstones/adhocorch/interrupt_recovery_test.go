//go:build darwin || linux

package adhocorch

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type interruptedRun struct {
	aoFixture
	dispatcher *aoPending
	leader     int
	runID      string
	workspace  string
	barrier    *os.Root
}

func awaitCrashCondition(t *testing.T, label string, ready func() bool) {
	t.Helper()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(30 * time.Second)
	for !ready() {
		select {
		case <-timeout:
			t.Fatalf("timed out waiting for %s", label)
		case <-tick.C:
		}
	}
}

func blockEngine(t *testing.T) interruptedRun {
	t.Helper()
	if runtime.GOOS == "linux" && os.Geteuid() != 0 {
		t.Skip("requires full native dispatcher identity")
	}
	f := noDefaults(t)
	// Self-signal after dispatcher death. Never signal a reusable engine PID.
	script := strings.ReplaceAll(e2eutil.OrchestrationAuthorEngine, "ENGINE", "codex")
	script = strings.Replace(script, `resume=""`, `if [ ! -f "$d/blocked" ]; then
 pwd -P > "$d/initial-workspace"
 echo "$$" > "$d/blocked"
 n=0
 while [ ! -f "$d/continue" ]; do
   if [ -f "$d/crash" ]; then kill -9 "$$"; fi
   n=$((n+1))
   [ "$n" -lt 1200 ] || exit 1
   sleep 0.05
 done
fi
resume=""`, 1)
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, "codex"), executortest.WithReadinessArgv(script, "login", "status"))
	barrier, err := os.OpenRoot(f.witness)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = barrier.Close() })
	p := f.start(t, 2*time.Minute, f.dispatchArgs("--model", "ao-design-model", "--workflow", aoStockProcess)...)
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = barrier.WriteFile("crash", nil, 0600)
			<-p.done
		}
	})
	r := interruptedRun{aoFixture: f, dispatcher: p, barrier: barrier}
	awaitCrashCondition(t, "fake engine", func() bool {
		select {
		case <-p.done:
			t.Fatal(p.result(t))
		default:
		}
		data, _ := barrier.ReadFile("blocked")
		r.leader, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return r.leader > 1
	})
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.daemonDB)
	awaitCrashCondition(t, "durable engine identity", func() bool {
		return db.QueryRow(`SELECT g.run_id FROM adhoc_execution_drains d JOIN adhoc_grants g USING(lease_token)
 WHERE runner_pid=? AND g.state='active' AND d.phase='running' AND drain_receipt IS NULL
 AND json_extract(owned_processes,'$[0].pid')=? AND json_extract(owned_processes,'$[0].group')=?
 AND json_extract(owned_processes,'$[0].parent_pid')=runner_pid AND json_extract(owned_processes,'$[0].birth')<>''
 AND json_extract(owned_processes,'$[0].nonce')=execution_id`, p.cmd.Process.Pid, r.leader, r.leader).Scan(&r.runID) == nil
	})
	data, err := barrier.ReadFile("initial-workspace")
	if err != nil {
		t.Fatal(err)
	}
	r.workspace = strings.TrimSpace(string(data))
	return r
}

func (r interruptedRun) crash(t *testing.T) {
	t.Helper()
	if err := r.dispatcher.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := r.barrier.WriteFile("crash", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := r.dispatcher.result(t); result.code != -1 {
		t.Fatal(result)
	}
	awaitCrashCondition(t, "leader reaped", func() bool { return errors.Is(syscall.Kill(r.leader, 0), syscall.ESRCH) })
	db := e2eutil.OpenCapstoneDBReadOnly(t, r.daemonDB)
	var n int
	err := db.QueryRow(`SELECT count(*) FROM adhoc_execution_drains d JOIN adhoc_grants g USING(lease_token)
 WHERE g.run_id=? AND d.phase='running' AND drain_receipt IS NULL AND runner_pid=?
 AND json_extract(owned_processes,'$[0].pid')=?`, r.runID, r.dispatcher.cmd.Process.Pid, r.leader).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("want one interrupted launch after SIGKILL, got %d: %v", n, err)
	}
}

func (r interruptedRun) inventory(t *testing.T, settled bool) adhoclease.BindingRecoveryEntry {
	t.Helper()
	raw := r.run(t, "workspace", "recovery-list", "--root", r.root)
	var list struct {
		Scan     string                            `json:"binding_scan"`
		Bindings []adhoclease.BindingRecoveryEntry `json:"retained_bindings"`
		Entries  []struct {
			Run                      string `json:"run_id"`
			Root, Disposition        string
			Reclaimable, Discardable bool
		}
	}
	if json.Unmarshal([]byte(raw), &list) != nil || list.Scan != "complete" {
		t.Fatal(raw)
	}
	for _, e := range list.Entries {
		if e.Run != r.runID {
			continue
		}
		if _, err := os.Stat(e.Root); err != nil || e.Root != r.workspace || e.Disposition != "recovery-unsettled" || e.Reclaimable || e.Discardable {
			t.Fatal(raw)
		}
		if settled && len(list.Bindings) == 0 {
			return adhoclease.BindingRecoveryEntry{}
		}
		if !settled && len(list.Bindings) == 1 {
			b := list.Bindings[0]
			if b.Run == r.runID && b.Task == r.task && len(b.Command) > 3 && b.Command[0] == "weft" && b.Command[2] == "recover-binding" && b.Command[3] == b.ID {
				return b
			}
		}
	}
	t.Fatal(raw)
	return adhoclease.BindingRecoveryEntry{}
}

func (r interruptedRun) refuse(t *testing.T, want ...string) {
	t.Helper()
	b := r.inventory(t, false)
	result := r.exec(t, time.Minute, r.root, b.Command[1:]...)
	if result.code == 0 {
		t.Fatal(result)
	}
	for _, s := range want {
		if !strings.Contains(result.stderr, s) {
			t.Fatalf("missing %q: %s", s, result)
		}
	}
	if after := r.inventory(t, false); after.Digest != b.Digest || after.AuditID != nil || after.GrantState != "active" {
		t.Fatal(after)
	}
}

func TestAdhocRecoveryRefusesLiveDispatcherMidStage(t *testing.T) {
	r := blockEngine(t)
	r.refuse(t, "owning run is live")
	if err := r.barrier.WriteFile("continue", nil, 0600); err != nil {
		t.Fatal(err)
	}
	aoAssertTerminal(t, r.dispatcher.result(t), "completed")
}

func TestAdhocRecoveryRefusesSurvivingGroupMember(t *testing.T) {
	r := blockEngine(t)
	// A direct child of the test in the engine group isolates group membership
	// from both the recorded leader PID and the dispatcher's parent chain.
	child := exec.CommandContext(t.Context(), "/bin/sleep", "90")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: r.leader}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}
	defer stop()
	r.crash(t)
	r.refuse(t, "PID "+strconv.Itoa(child.Process.Pid), "group "+strconv.Itoa(r.leader), "wait", "recovery-list")
	if group, err := syscall.Getpgid(child.Process.Pid); err != nil || group != r.leader {
		t.Fatal(group, err)
	}
	stop()
	b := r.inventory(t, false)
	r.run(t, b.Command[1:]...)
	r.inventory(t, true)
}

func TestAdhocRecoveryKilledMidStagePrintedCommands(t *testing.T) {
	r := blockEngine(t)
	r.crash(t)
	b := r.inventory(t, false)
	f := r.aoFixture
	// Execute the printed argv literally, including the fixture audit reason
	// and the non-owner identity YOUR_ID. Never run through a shell.
	policy := f.run(t, b.Command[1:]...)
	r.inventory(t, true)
	task := f.object(t, printedCommand(t, policy, "weft tasks get ")...)
	if claimed, _ := task["claimed_by"].(string); claimed == "" {
		t.Fatalf("settlement lost claim: %v", task)
	}
	refusal := f.exec(t, time.Minute, f.root, printedCommand(t, policy, "weft tasks release ")...)
	var failure struct{ Code, Message string }
	if refusal.code == 0 || json.NewDecoder(strings.NewReader(refusal.out+refusal.stderr)).Decode(&failure) != nil || failure.Code != "FORBIDDEN" {
		t.Fatal(refusal)
	}
	f.run(t, printedCommand(t, failure.Message, "weft tasks release ")...)
	repaired := f.object(t, printedCommand(t, policy, "weft tasks get ")...)
	if claimed, _ := repaired["claimed_by"].(string); repaired["status"] != "todo" || claimed != "" {
		t.Fatal("claim repair failed")
	}
	rerun := f.exec(t, 2*time.Minute, f.root, printedCommand(t, policy, "weft tasks dispatch ")...)
	aoAssertTerminal(t, rerun, "completed")
	if aoField(t, rerun.out, "run") == r.runID || aoField(t, rerun.out, "workspace") == r.workspace {
		t.Fatal("redispatch reused interrupted run or workspace")
	}
	grants := f.grants(t)
	if len(grants) != 2 || !adhoclease.GrantReleased(grants[0].State) || !grants[1].TerminalOperationID.Valid {
		t.Fatal("expected retired original grant and a fresh terminal grant")
	}
	if op := f.operation(t, grants[1].TerminalOperationID.String); op.Kind != "complete" || op.State != "confirmed" {
		t.Fatal(op)
	}
	if status := f.taskStatus(t); status != "completed" || aoResultLine(t, rerun.out).get("result") != "validated" {
		t.Fatalf("stock workflow status=%q: %s", status, rerun)
	}
	r.inventory(t, true)
}
