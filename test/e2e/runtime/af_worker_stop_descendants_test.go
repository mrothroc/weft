//go:build unix

package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAFWorkerStopLeavesNoDescendants proves the stop barrier is real: after the
// worker is stopped, NOTHING the worker spawned may still be running or still
// writing to the fixture root.
//
// The defect this guards: exec.CommandContext's default cancel SIGKILLs only the
// direct child, so `weft worker start`'s plugin child, engine child, and the
// engine's shell grandchildren are reparented to launchd/init and keep going.
// The fixture's fake codex shim sleeps and then appends an `end <task> ...` line
// to E2E_ENGINE_EXEC_LOG, and its stdout is a pipe, so a surviving descendant is
// observable two ways: a still-live pid, and a NEW exec-log line appearing after
// stop() returned.
//
// The probe is a live process-tree snapshot rooted at the worker's pid
// (e2eutil.DescendantPids), NOT a process-group query. That matters: a
// group-based probe only works once the fix is in place, so it could not fail on
// the unfixed helper and would be a vacuous guard. A tree snapshot works in both
// worlds — the worker, the plugin child, the engine child and the shim's
// shell/sleep are all reachable from the worker's pid while it lives, and after
// the stop the survivors are reparented away from it.
//
// Unix-only: on other platforms pidAlive is always false, so this test would pass
// without observing anything.
//
// Honest reach: a descendant that escapes BOTH the tree and the group (a
// deliberate setsid/double-fork daemon) is not covered by either probe; this
// test does not claim it. See e2eutil/af_process_group.go.
func TestAFWorkerStopLeavesNoDescendants(t *testing.T) {
	// A long engine sleep keeps the descendant tree ALIVE across the stop; a
	// settled task would let the test pass vacuously (nothing left to orphan).
	env := e2eutil.NewLocalWorkerEnv(t, 30*time.Second)

	project := e2eutil.StringField(t, e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{
		"action": "create", "name": "worker stop descendants", "process_name": "software-engineering",
	})), "id")
	task := env.CreateTask(t, project, "worker stop descendants", "LOCAL_WORKER_SUCCESS")
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	enqueue := env.MCP.CallTool("daemon", map[string]any{"action": "enqueue", "task_id": task, "executor": "codex", "workflow": "software-engineering", "model": "gpt-5"})
	if got := e2eutil.ToolObject(t, enqueue)["status"]; got != "enqueued" {
		t.Fatalf("enqueue status=%v", got)
	}

	_, stopWorker := afStartWorker(t, env)
	workerPid := afWorkerPid(t, env)

	// Readiness must be a real descendant-existing signal, never a sleep: wait
	// until the fake codex shim has STARTED, i.e. the engine child (and its shell
	// grandchild) exist. Without this the stop could race the spawn and the test
	// would prove nothing.
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		descendants, err := e2eutil.DescendantPids(workerPid)
		if err != nil {
			t.Fatalf("process table unreadable: %v", err)
		}
		if afExecLogLines(t, env) > 0 && len(descendants) >= 1 {
			break
		}
		if time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, filepath.Join(env.Root, "worker-stderr.log"))
			t.Fatalf("worker pid %d never spawned a live descendant: descendants=%v exec.log=%q",
				workerPid, descendants, string(mustRead(t, env.ExecLog)))
		}
		time.Sleep(25 * time.Millisecond)
	}
	before, err := e2eutil.DescendantPids(workerPid)
	if err != nil {
		t.Fatalf("process table unreadable: %v", err)
	}
	linesBefore := afExecLogLines(t, env)
	// Capture start identities before stop. Command text can be empty or
	// parenthesized during transition; exec changes it without changing the PID.
	identities := afCaptureDescendantIdentities(t, before)
	if len(identities) == 0 {
		t.Fatalf("no live descendant left to track before the stop (walked %v): the survivor check would pass vacuously", before)
	}
	t.Logf("before stop: worker pid=%d descendants=%v exec-log lines=%d", workerPid, before, linesBefore)

	stopWorker()

	// (1) every process the fixture had running must be gone. This is the
	// assertion the unfixed helper fails: the plugin/engine/grandchildren outlive
	// the SIGKILL to the direct child. Check each retained PID against its birth
	// identity, even if it no longer appears in the worker's tree.
	for _, pid := range before {
		observed, tracked := identities[pid]
		if !tracked {
			continue
		}
		live, err := e2eutil.ProbeDescendantStart(pid)
		if errors.Is(err, procidentity.ErrProcessGone) || errors.Is(err, procidentity.ErrProcessExited) {
			continue
		}
		if err != nil {
			t.Fatalf("probe descendant %d after stop: %v", pid, err)
		}
		same, err := e2eutil.SameProcessStart(observed, live)
		if err != nil {
			t.Fatalf("compare descendant %d start identity: %v", pid, err)
		}
		if !same {
			t.Logf("pid %d has a different start identity; treating as PID reuse", pid)
			continue
		}
		t.Errorf("after stop: pid %d survived the stop barrier (started %s)", pid, observed.StartedAt)
	}

	// (2) the worker's own tree must be empty. Secondary: reparented survivors
	// are no longer descendants, so this can only see processes still attached.
	if left, err := e2eutil.DescendantPids(workerPid); err != nil {
		t.Fatalf("process table unreadable: %v", err)
	} else if len(left) > 0 {
		t.Errorf("after stop: worker pid %d still has live descendant(s) %v", workerPid, left)
	}
	// (3) no descendant wrote after the barrier. This is the symptom that made
	// TestAFEscalationReleasesQueueRow flaky.
	if after := afExecLogLines(t, env); after != linesBefore {
		t.Errorf("after stop: exec log grew from %d to %d line(s) — a descendant kept writing after the stop barrier:\n%s",
			linesBefore, after, string(mustRead(t, env.ExecLog)))
	}
}

func afCaptureDescendantIdentities(t *testing.T, pids []int) map[int]procidentity.Identity {
	t.Helper()
	identities := make(map[int]procidentity.Identity, len(pids))
	for _, pid := range pids {
		identity, err := e2eutil.ProbeDescendantStart(pid)
		if errors.Is(err, procidentity.ErrProcessGone) || errors.Is(err, procidentity.ErrProcessExited) {
			t.Logf("pid %d exited before identity capture; not tracked", pid)
			continue
		}
		if err != nil || identity.StartedAt.IsZero() {
			t.Fatalf("capture descendant %d start identity: %v", pid, err)
		}
		identities[pid] = identity
	}
	return identities
}

// afWorkerPid reads the running worker's pid from its runtime-registry entry.
func afWorkerPid(t *testing.T, env *e2eutil.LocalWorkerEnv) int {
	t.Helper()
	dir := e2eutil.WorkerRuntime(t, env.Home, e2eutil.BuildTestEnv(env.Home, "")).Workers()
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	for {
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, ent := range entries {
				if filepath.Ext(ent.Name()) != ".json" {
					continue
				}
				raw, readErr := os.ReadFile(filepath.Join(dir, ent.Name()))
				if readErr != nil {
					continue
				}
				var entry struct {
					PID int `json:"pid"`
				}
				if json.Unmarshal(raw, &entry) == nil && entry.PID > 0 {
					return entry.PID
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no worker pid in runtime registry under %s (last err: %v)", dir, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// afExecLogLines counts the lines the fake codex shim has appended so far.
func afExecLogLines(t *testing.T, env *e2eutil.LocalWorkerEnv) int {
	t.Helper()
	raw, err := os.ReadFile(env.ExecLog)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read exec log: %v", err)
	}
	n := 0
	for _, b := range raw {
		if b == '\n' {
			n++
		}
	}
	return n
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return []byte("(read failed: " + err.Error() + ")")
	}
	return raw
}
