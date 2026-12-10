//go:build darwin || linux

package unifieddispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const crashLeaseTTL = 4 * time.Second

type crashCapture struct {
	f           *fixture
	task        string
	epoch       *e2eutil.WorkerConcurrencyEpoch
	engine      *e2eutil.EngineObservation
	lease       executor.TaskLease
	workerID    string
	providerDir string
	renewal     worker.LeaseRenewal
	releaseID   string
	scheduler   *commandRun
}

func prepareCrash(t *testing.T, binaries tools, native string, scheduler bool, mode ...string) *crashCapture {
	wedged := len(mode) > 0 && mode[0] == "wedged"
	dedicated := len(mode) > 0 && mode[0] == "dedicated"
	timeout := "30s"
	if wedged {
		timeout = "4s"
	}
	f := newFixture(t, binaries, timeout)
	if wedged {
		f.pub.ChildEnv = append(f.pub.ChildEnv, "UNIFIED_ENGINE_MODE=wedged")
	}
	launcher := filepath.Join(t.TempDir(), "short-lease-provider")
	// This is a test executable, not a special host startup path. Its external
	// TestMain reuses the parent's already-private runtime environment.
	script := "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1\nexec '" + native + "' -test.run '^TestUnifiedNativeProvider$'\n"
	e2eutil.WritePublicationFixture(t, launcher, script, 0700)
	config := map[string]any{"Binary": launcher, "Spool": f.spool, "HoldRenewals": !wedged}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.pub.Env.Root, ".weft", "plugins", "weft-local", "bin", "weft-local.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(f.pub.Env.Root, ".weft", "daemon.yaml")
	var originalConfig []byte
	if dedicated {
		var err error
		originalConfig, err = os.ReadFile(configPath)
		if err != nil {
			t.Fatal(err)
		}
		config := strings.ReplaceAll(string(originalConfig), "max_concurrent: 2", "max_concurrent: 1")
		e2eutil.WritePublicationFixture(t, configPath, config+"\nworkspace_policy: dedicated\n", 0600)
	}
	epoch := e2eutil.StartWorkerConcurrencyEpoch(t, e2eutil.PublicationBinary(), f.pub.Env, "short-ttl", false, f.pub.ChildEnv...)
	if dedicated {
		e2eutil.WorkerConcurrencyWait(t, "dedicated predecessor did not register", func() bool {
			return successfulCalls(t, f.spool, hostproto.MethodWorkerRegister) > 0
		})
		// Restore the scheduler's spare capacity after worker registration.
		e2eutil.WritePublicationFixture(t, configPath, string(originalConfig), 0600)
	}
	task := f.task("owned worker crash capture")
	var releaseID string
	var producer *commandRun
	if scheduler {
		release := e2eutil.ToolObject(t, f.pub.Env.MCP.CallTool("releases", map[string]any{"action": "create", "project_id": f.pub.Project, "name": "crash frontier"}))
		releaseID = e2eutil.StringField(t, release, "id")
		for _, args := range [][]string{{"tasks", "update", "--task-id", task, "--update-fields", fmt.Sprintf(`{"release_id":%q}`, releaseID)}, {"releases", "update", "--release-id", releaseID, "--status", "in_progress"}} {
			if out, err := f.pub.CLI(args...); err != nil {
				t.Fatalf("scheduler scope %v %s", err, out)
			}
		}
		producer = f.start("scheduler", "start", "--silent")
	} else {
		f.dispatch(task, "pool")
	}
	engine := f.next()
	if engine.State != "working" || engine.Phase != "entered" {
		t.Fatalf("crash must precede first commit: %+v", engine)
	}
	capture := &crashCapture{f: f, task: task, epoch: epoch, engine: engine, releaseID: releaseID, scheduler: producer}
	e2eutil.WorkerConcurrencyWait(t, "native first renewal not confirmed", func() bool {
		dirs, err := filepath.Glob(filepath.Join(f.spool, "provider-*", "renewal-confirmed"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range dirs {
			dir := filepath.Dir(file)
			lease, identity, ok := capturedLease(t, dir, task)
			if !ok {
				continue
			}
			if dedicated && identity.MaxParallel != 1 {
				t.Fatalf("dedicated predecessor registered with %d slots, want 1", identity.MaxParallel)
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var response transport.Response
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(response.Result, &capture.renewal); err != nil {
				t.Fatal(err)
			}
			capture.lease, capture.workerID, capture.providerDir = lease, identity.WorkerID, dir
			return true
		}
		return false
	})
	if !wedged {
		// Arm the relay after confirmed renewal. The dedicated predecessor has
		// one slot, occupied by this grant, so only the multi-slot predecessor
		// can send an allocation poll while the grant is live.
		e2eutil.WritePublicationFixture(t, filepath.Join(f.spool, "hold-renewals"), "", 0600)
		e2eutil.WorkerConcurrencyWait(t, "native next renewal/spare poll barrier missing", func() bool {
			barriers := []string{"renewal-held"}
			if !dedicated {
				barriers = append(barriers, "lease-poll-held")
			}
			for _, barrier := range barriers {
				if _, err := os.Stat(filepath.Join(capture.providerDir, barrier)); os.IsNotExist(err) {
					return false
				} else if err != nil {
					t.Fatal(err)
				}
			}
			return true
		})
	}
	if capture.lease.LeaseTimeout != crashLeaseTTL || capture.renewal.ExpiresAt.Sub(capture.renewal.ServerTime) != crashLeaseTTL {
		t.Fatalf("bound native TTL not test-sized: lease=%v confirmed=%v", capture.lease.LeaseTimeout, capture.renewal.ExpiresAt.Sub(capture.renewal.ServerTime))
	}
	if scheduler {
		f.assertSchedulerOrigin(task)
	}
	return capture
}
func frames(t *testing.T, path string) [][]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil
	}
	return bytes.Split(data[:end], []byte{'\n'})
}
func capturedLease(t *testing.T, dir, task string) (executor.TaskLease, worker.WorkerIdentity, bool) {
	t.Helper()
	methods := map[string]string{}
	var identity worker.WorkerIdentity
	for _, frame := range frames(t, filepath.Join(dir, "requests")) {
		var req transport.Request
		if json.Unmarshal(frame, &req) != nil {
			t.Fatal("invalid complete native request frame")
		}
		methods[req.RequestID] = req.Method
		if req.Method == "worker_register" {
			var p hostproto.WorkerRegisterParams
			if err := json.Unmarshal(req.Params, &p); err != nil {
				t.Fatal(err)
			}
			identity = p.Identity
		}
	}
	for _, frame := range frames(t, filepath.Join(dir, "responses")) {
		var response transport.Response
		if json.Unmarshal(frame, &response) != nil {
			t.Fatal("invalid complete native response frame")
		}
		if methods[response.RequestID] != "worker_lease" || response.Error != nil {
			continue
		}
		wire, err := coreproto.DecodeWorkerLease(response.Result)
		if err != nil {
			t.Fatal(err)
		}
		lease := wire.ToTaskLease()
		if lease.TaskID == task {
			return lease, identity, true
		}
	}
	return executor.TaskLease{}, worker.WorkerIdentity{}, false
}
func snapshotRows(t *testing.T, db *sql.DB, task string) string {
	t.Helper()
	result := map[string][]map[string]any{}
	for table, column := range map[string]string{"task_queue": "task_id", "tasks": "id", "task_status_log": "task_id", "task_progress": "task_id"} {
		rows, err := db.Query("SELECT * FROM "+table+" WHERE "+column+"=? ORDER BY rowid", task)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]any, len(columns))
			args := make([]any, len(columns))
			for i := range values {
				args[i] = &values[i]
			}
			if err := rows.Scan(args...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			for i, key := range columns {
				if raw, ok := values[i].([]byte); ok {
					values[i] = string(raw)
				}
				row[key] = values[i]
			}
			result[table] = append(result[table], row)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
func poolCrash(t *testing.T, binaries tools, native string) {
	c := prepareCrash(t, binaries, native, false)
	p, err := weftlocal.New(c.f.pub.Env.DBPath, weftlocal.WithProjectRoot(c.f.pub.Env.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	survivor, err := p.DaemonCapabilities().NewTaskLeaser(c.workerID, c.f.pub.Env.Root, []string{"codex"})
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{Run: c.lease.Run, ExecutionID: c.lease.ExecutionID, TaskID: c.task, Lease: c.lease.Run.Lease}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	if reason, err := survivor.CheckLeaseRef(ctx, binding.Lease); err != nil || reason != "" {
		t.Fatalf("survivor live positive control refused: %s %v", reason, err)
	}
	owned := ownedProcesses(t, c.epoch.Cmd.Process.Pid, nil)
	t.Cleanup(func() { cleanupProcesses(t, owned) })
	before := snapshotRows(t, c.f.pub.Env.DB, c.task)
	if err := c.epoch.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.epoch.Exited:
	case <-time.After(5 * time.Second):
		t.Fatal("owned killed worker did not join")
	}
	stop := time.NewTimer(crashLeaseTTL)
	defer stop.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	expired := false
	for {
		if got := snapshotRows(t, c.f.pub.Env.DB, c.task); got != before {
			t.Fatalf("loser wrote after worker kill: before=%s after=%s", before, got)
		}
		if _, err := os.Stat(c.engine.CWD); err != nil {
			t.Fatalf("loser cleaned retained workspace after hard-kill: %v", err)
		}
		if got := len(c.f.barrier.Snapshot()); got != 1 {
			t.Fatalf("engine wrote after worker kill: entries=%d", got)
		}
		reason, err := survivor.CheckLeaseRef(ctx, binding.Lease)
		if reason == executor.LeaseLossExpired && err == nil {
			expired = true
		} else if err != nil {
			t.Fatalf("unexpected survivor fencing: %s %v", reason, err)
		}
		select {
		case <-stop.C:
			if !expired {
				t.Fatal("survivor did not observe native fenced expiry within TTL")
			}
			if got := c.f.pub.Git("rev-parse", "--verify", c.engine.Branch); got != c.engine.Base {
				t.Fatalf("result branch advanced after worker kill: %s", got)
			}
			assertNoCrashReports(t, c)
			return
		case <-tick.C:
		}
	}
}
func assertNoCrashReports(t *testing.T, c *crashCapture) {
	t.Helper()
	for _, frame := range frames(t, filepath.Join(c.providerDir, "requests")) {
		var req transport.Request
		if json.Unmarshal(frame, &req) != nil {
			t.Fatal("invalid ledger")
		}
		switch req.Method {
		case "worker_complete", "worker_fail", "worker_escalate", "worker_gate_evaluation":
			t.Fatalf("dead worker submitted later effect %s", req.Method)
		}
	}
}
func schedulerCrashPrefix(t *testing.T, binaries tools, native string) {
	c := prepareCrash(t, binaries, native, true)
	owned := ownedProcesses(t, c.epoch.Cmd.Process.Pid, nil)
	t.Cleanup(func() { cleanupProcesses(t, owned) })
	if err := c.epoch.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.epoch.Exited:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler worker hard-kill did not join")
	}
	// The captured immutable row/run/grant and still-running producer are the
	// shared prefix for the separate native hold/list/release subtest.
	if c.lease.Run.RunID == "" || c.providerDir == "" {
		t.Fatal("scheduler hard-kill lost accepted capture")
	}
}

// Unlike the dead-host probe, this companion keeps the original holder alive.
// The stale write attempts the real same-transaction native progress boundary.
func liveExpiry(t *testing.T, binaries tools, native string) {
	c := prepareCrash(t, binaries, native, false)
	owned := ownedProcesses(t, c.epoch.Cmd.Process.Pid, nil)
	t.Cleanup(func() { cleanupProcesses(t, owned) })
	p, err := weftlocal.New(c.f.pub.Env.DBPath, weftlocal.WithProjectRoot(c.f.pub.Env.Root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	leaser, err := p.DaemonCapabilities().NewTaskLeaser(c.workerID, c.f.pub.Env.Root, []string{"codex"})
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{Run: c.lease.Run, ExecutionID: c.lease.ExecutionID, TaskID: c.task, Lease: c.lease.Run.Lease}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	// Positive control admits the actual transaction while the grant is live.
	calls := 0
	if err := leaser.WithLeaseMutation(ctx, p.Store(), false, func(context.Context, storage.Store) error { calls++; return nil }); err != nil || calls != 1 {
		t.Fatalf("live native mutation control: calls=%d err=%v", calls, err)
	}
	e2eutil.WorkerConcurrencyWait(t, "live grant did not expire on native clock", func() bool {
		reason, err := leaser.CheckLeaseRef(ctx, binding.Lease)
		if err != nil {
			t.Fatal(err)
		}
		return reason == executor.LeaseLossExpired
	})
	before := snapshotRows(t, c.f.pub.Env.DB, c.task)
	staleEntered := false
	err = leaser.WithLeaseMutation(ctx, p.Store(), false, func(ctx context.Context, store storage.Store) error {
		staleEntered = true
		_, err := store.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: c.task, Percentage: 55, Notes: "stale holder must not write"})
		return err
	})
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossExpired || staleEntered {
		t.Fatalf("stale native mutation was not fenced: entered=%v err=%v", staleEntered, err)
	}
	if after := snapshotRows(t, c.f.pub.Env.DB, c.task); after != before {
		t.Fatalf("stale holder changed native rows: before=%s after=%s", before, after)
	}
	select {
	case <-c.epoch.Exited:
		t.Fatal("live-expiry companion's worker was killed")
	default:
	}
	c.epoch.Stop()
}
