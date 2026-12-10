//go:build darwin || linux

package unifieddispatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// wedgedEngineTimeout verifies timeout settlement, process disappearance and
// retained evidence. TERM/grace/KILL ordering is owned by core/execproc tests:
// TestEngineTerminationGraceAndJoinAdmission (termination_test.go),
// TestEngineTerminationConcurrentStopIsOneSequence (termination_test.go),
// TestEngineTerminationProofJoinDoesNotHoldAdmissionMutex (termination_test.go),
// and TestEngineTerminationNativeProcessGroup (termination_unix_test.go).
// The standard-library backstop and identity-bound descendant cleanup are also
// active here, so eventual disappearance cannot isolate the helper's KILL phase.
func wedgedEngineTimeout(t *testing.T, binaries tools, native string) {
	c := prepareCrash(t, binaries, native, false, "wedged")
	baseline := c.f.receiveBaseline()
	t.Cleanup(func() { c.f.assertRemote(baseline) })
	rows, err := (procidentity.ExecutionProbe{}).Census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var identity execproc.ProcessIdentity
	for _, row := range rows {
		if row.PID == c.engine.PID {
			identity = row
		}
	}
	if identity.PID == 0 || identity.Group <= 0 {
		t.Fatal("live engine census control missing")
	}
	owned := ownedProcesses(t, c.epoch.Cmd.Process.Pid, nil)
	t.Logf("wedged engine ownership: pid=%d group=%d birth=%s", identity.PID, identity.Group, identity.Birth)
	t.Cleanup(func() {
		cleanupProcesses(t, owned)
		if err := syscall.Kill(identity.PID, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("wedged engine remained after identity-bound cleanup: %v", err)
		}
		t.Logf("wedged cleanup verified: pid=%d absent", identity.PID)
	})
	if err := syscall.Kill(identity.PID, 0); err != nil {
		t.Fatalf("engine live control: %v", err)
	}
	c.f.release(c.engine)
	committed := c.f.next()
	if committed.Phase != "committed" || committed.State != "working" {
		t.Fatalf("wedged commit readiness: %+v", committed)
	}
	// Do not release the committed barrier. The engine ignores TERM and remains
	// blocked in a real read; the shipped cancellation path must settle it.
	waitWedgedSettlement(t, c, identity)
	if err := syscall.Kill(identity.PID, 0); !errors.Is(err, syscall.ESRCH) {
		if err != nil {
			t.Fatalf("engine PID probe failed after timeout: %v", err)
		}
		if processesGone(t, []execproc.ProcessIdentity{identity}) {
			t.Fatal("engine PID probe and census disagree")
		}
		t.Fatalf("wedged engine survived timeout: pid=%d group=%d", identity.PID, identity.Group)
	}
	if err := syscall.Kill(-identity.Group, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("wedged engine group survived timeout: %v", err)
	}
	if !processesGone(t, []execproc.ProcessIdentity{identity}) {
		t.Fatal("engine census still owns live process")
	}
	evidence := timeoutReports(t, c)
	if evidence != 1 {
		t.Fatalf("typed timeout report count=%d", evidence)
	}
	var recorded int
	if err := c.f.pub.Env.DB.QueryRow("SELECT count(*) FROM task_status_log WHERE task_id=? AND reason LIKE ?", c.task, "%"+executor.ExecutionTimeoutReason+"%").Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("durable timeout evidence=%d: %v", recorded, err)
	}
	if got := c.f.pub.Git("rev-parse", "--verify", committed.Branch); got != committed.Head {
		t.Fatal("timeout result branch not retained")
	}
	c.f.pub.Git("merge-base", "--is-ancestor", committed.Head, committed.Branch)
	if data, err := os.ReadFile(filepath.Join(committed.CWD, "wedged-dirty.txt")); err != nil || !strings.Contains(string(data), "retained") {
		t.Fatalf("timeout erased retained dirty material: %v", err)
	}
	before := snapshotRows(t, c.f.pub.Env.DB, c.task)
	effects := timeoutEffectCalls(t, c)
	poll := successfulCalls(t, c.f.spool, "worker_lease")
	e2eutil.WorkerConcurrencyWait(t, "worker did not resume polling after terminal", func() bool { return successfulCalls(t, c.f.spool, "worker_lease") > poll })
	c.epoch.Stop()
	if after := snapshotRows(t, c.f.pub.Env.DB, c.task); after != before || timeoutReports(t, c) != 1 || timeoutEffectCalls(t, c) != effects {
		t.Fatal("late timeout effect after settlement")
	}
	if len(c.f.barrier.Snapshot()) != 2 {
		t.Fatal("work advanced after timeout")
	}
}

func waitWedgedSettlement(t *testing.T, c *crashCapture, identity execproc.ProcessIdentity) {
	t.Helper()
	deadline := time.NewTimer(e2eutil.WorkerTerminalTimeout)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		var status string
		if err := c.f.pub.Env.DB.QueryRow("SELECT status FROM task_queue WHERE task_id=?", c.task).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status == "failed" {
			return
		}
		select {
		case <-deadline.C:
			if err := syscall.Kill(identity.PID, 0); err == nil && !processesGone(t, []execproc.ProcessIdentity{identity}) {
				t.Fatalf("wedged engine survived timeout: pid=%d group=%d", identity.PID, identity.Group)
			}
			t.Fatal("wedged timeout did not settle without a confirmed live engine witness")
		case <-poll.C:
		}
	}
}

func timeoutReports(t *testing.T, c *crashCapture) int {
	t.Helper()
	count := 0
	for _, raw := range frames(t, filepath.Join(c.providerDir, "requests")) {
		var req transport.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		switch req.Method {
		case "worker_complete", "worker_escalate":
			t.Fatal("timeout submitted wrong terminal kind")
		case "worker_fail":
			var p coreproto.WorkerFailParams
			if err := json.Unmarshal(req.Params, &p); err != nil {
				t.Fatal(err)
			}
			if p.Reason != executor.ExecutionTimeoutReason || p.ProcessDrain == nil || p.ProcessDrain.State != "proven_drained" || len(p.ProcessDrain.Evidence) == 0 {
				t.Fatalf("missing typed timeout/process drain: %+v", p)
			}
			found := false
			for _, e := range p.ProcessDrain.Evidence {
				if !e.DrainKnown || !e.Joined {
					t.Fatal("timeout drain unproven")
				}
				if e.Leader.PID == c.engine.PID {
					found = true
				}
			}
			if !found {
				t.Fatal("timeout evidence does not cover engine")
			}
			count++
		}
	}
	return count
}

// Compare attempted effect calls, including refused ones, across the post-terminal
// completed poll and the joined worker. Read-only lease/heartbeat traffic is free.
func timeoutEffectCalls(t *testing.T, c *crashCapture) int {
	t.Helper()
	n := 0
	for _, raw := range frames(t, filepath.Join(c.providerDir, "requests")) {
		var req transport.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatal(err)
		}
		switch req.Method {
		case coreproto.MethodWorkerComplete, coreproto.MethodWorkerFail, coreproto.MethodWorkerEscalate, host.MethodWorkerProgress, host.MethodWorkerOutput, host.MethodWorkerArtifact, host.MethodWorkerGateEvaluation:
			n++
		}
	}
	return n
}
