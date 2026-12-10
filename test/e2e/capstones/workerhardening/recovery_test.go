//go:build darwin || linux

package workerhardening

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/mcp"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type hardeningRecoveryEvent struct {
	Kind, Winner, HoldID string
	Release              public.WorkerReleaseHoldParams
	Audit                *public.WorkerHoldReleaseAudit
}

type hardeningRecoveryOwner struct {
	output *os.File
	reader *transport.Reader
	writer *transport.Writer
	done   chan error
	log    hardeningOutput
	joined bool
}

func hardeningRecoveryArm(t *testing.T, b hardeningBinaries, winner string) {
	defer hardeningCost(t)()
	setupDone := hardeningPhase(t, "recovery-setup")
	f := newHardeningScenario(t, b, 8, true)
	// This helper only creates the native retained hold. Its own process exits
	// before the recovery companion reopens the file, discarding volatile state.
	//nolint:gosec // G702: binary is the parent's built, hashed and race-verified private provider test binary.
	setup := exec.CommandContext(t.Context(), b.provider, "-test.run=^TestWorkerHardeningRecoverySetup$", "-test.count=1", "-test.v")
	setup.Dir = f.root
	setup.Env = append(os.Environ(), "GO_WORKER_HARDENING_ACTIVE=1", "WEFT_PROJECT_ROOT="+f.root)
	if out, err := setup.CombinedOutput(); err != nil || strings.Contains(string(out), "--- SKIP") {
		t.Fatalf("native recovery setup failed: %v\n%s", err, out)
	}
	engine := filepath.Join(t.TempDir(), "fixture-engine")
	executortest.WriteFakeEngine(t, engine, "#!/bin/sh\nset -eu\nprintf 'ready\\n' >&3\nIFS= read -r finish\nprintf 'fixture result\\n'\n")
	setupDone()
	child := hardeningStartRecoveryOwner(t, b, f.root, winner, engine)
	var event hardeningRecoveryEvent
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()

		loaded := child.event(t, "loaded")
		// Same-run public listing positive control, before either resolver mutates.
		hardeningRecoveryListing(t, b, f.root, loaded.HoldID, true)
		child.send(t, "race")
		event = child.event(t, "composed")
		if event.HoldID != loaded.HoldID || event.Winner != winner || event.Release.ExpectedHoldRevision != 2 {
			t.Fatal("recovery companion receipt identity changed")
		}
		t.Logf("arm=B evidence=Composed winner=%s workers=8 real_sqlite_busy=1", winner)
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()

		args := []string{"worker", "release-hold", event.HoldID, "--expected-revision", "2", "--reason", event.Release.Reason, "--request-id", event.Release.OperationID, "--json"}
		out, err := hardeningRecoveryHost(t, b, f.root, args...)
		if winner == "release" {
			receipt, decodeErr := public.DecodeWorkerReleaseHoldResult(out)
			if err != nil || decodeErr != nil || !receipt.Replayed || event.Audit == nil || !reflect.DeepEqual(receipt.Audit, *event.Audit) {
				t.Fatalf("assembled audited release replay changed receipt: %v %v %s", err, decodeErr, out)
			}
		} else {
			var status *exec.ExitError
			var wire struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if !errors.As(err, &status) || status.ExitCode() != 4 || json.Unmarshal(out, &wire) != nil || wire.Error.Code != "process_hold_conflict" {
				t.Fatalf("assembled release loser lost typed conflict: %v %s", err, out)
			}
		}
		hardeningRecoveryListing(t, b, f.root, event.HoldID, false)
		child.send(t, "checkpoint")
		child.event(t, "checkpoint")
		t.Logf("arm=B evidence=Assembled winner=%s workers=8 public_release_receipt_checked=1", winner)
	})
	if t.Failed() {
		return
	}
	child.send(t, "finish")
	child.join(t)
	assertHardeningDeadlineLedger(t, f.root)
	// Ordinary load rows must still complete once after the same workers are
	// explicitly released and joined; the retained recovery target is separate.
	assertHardeningAssembled(t, b, f, hardeningReceipt{Workers: 8, Completed: 8})
}

func hardeningRecoveryHost(t *testing.T, b hardeningBinaries, root string, args ...string) ([]byte, error) {
	t.Helper()
	//nolint:gosec // G702: selected host is built, hashed and race-verified by this test's snapshot builder.
	cmd := exec.CommandContext(t.Context(), b.host, args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "WEFT_PROJECT_ROOT="+root, "GO_WORKER_HARDENING_PROVIDER_ACTIVE=1", "WEFT_WORKER_CREDENTIAL=")
	return cmd.Output()
}
func hardeningRecoveryListing(t *testing.T, b hardeningBinaries, root, id string, held bool) {
	t.Helper()
	out, err := hardeningRecoveryHost(t, b, root, "worker", "list", "--json")
	if err != nil {
		t.Fatalf("assembled drain listing failed: %v %s", err, out)
	}
	result, err := host.DecodeWorkerListResult(out, true)
	if err != nil {
		t.Fatalf("assembled drain listing decode: %v %s", err, out)
	}
	count := 0
	for _, w := range result.Workers {
		for _, h := range w.ProcessDrains {
			if h.HoldID == id {
				if h.State != "held_unknown" || h.HoldRevision != 1 || h.Drain == nil {
					t.Fatal("public held-slot evidence incomplete")
				}
				count++
			}
		}
	}
	want := 0
	if held {
		want = 1
	}
	if count != want {
		t.Fatal("public capacity listing did not match exactly one resolution")
	}
	t.Logf("arm=B evidence=Assembled held_slot_listing=%d", count)
}

func hardeningStartRecoveryOwner(t *testing.T, b hardeningBinaries, root, winner, engine string) *hardeningRecoveryOwner {
	t.Helper()
	input, commands, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	events, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	//nolint:gosec // G702: private owner test binary is built, hashed, race-verified and warmed by the snapshot builder.
	cmd := exec.Command(b.recovery, "-test.run=^TestWorkerHardeningRecoveryCompanion$", "-test.count=1", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GO_WORKER_HARDENING_ACTIVE=1", "GO_WORKER_HARDENING_WINNER="+winner, "GO_WORKER_HARDENING_CORE_BINARY="+b.core, "GO_WORKER_HARDENING_ADAPTER_BINARY="+b.adapter, "GO_WORKER_HARDENING_PROVIDER="+b.provider, "GO_WORKER_HARDENING_MANIFEST="+b.manifest, "GO_WORKER_HARDENING_ENGINE="+engine, "WEFT_PROJECT_ROOT="+root)
	c := &hardeningRecoveryOwner{output: events, reader: transport.NewReader(events), writer: transport.NewWriter(commands), done: make(chan error, 1)}
	cmd.Stdout, cmd.Stderr = &c.log, &c.log
	cmd.ExtraFiles = []*os.File{input, output}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = input.Close()
	_ = output.Close() // Child owns its duplicates after Start.
	go func() { c.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if !c.joined {
			_ = c.writer.WriteFrame("finish") // Best-effort graceful handshake; the owner joins its eight-worker load.
			select {
			case <-c.done:
			case <-time.After(120 * time.Second):
				_ = cmd.Process.Kill()
				<-c.done
			}
		} // Only this test's child; the watchdog is a failure backstop.
		_ = commands.Close()
		_ = events.Close() // Owned phase pipe cleanup.
	})
	return c
}
func (c *hardeningRecoveryOwner) send(t *testing.T, command string) {
	t.Helper()
	if err := c.writer.WriteFrame(command); err != nil {
		t.Fatalf("recovery owner command: %v\n%s", err, hardeningAssertionLines(c.log.String()))
	}
}
func (c *hardeningRecoveryOwner) event(t *testing.T, want string) hardeningRecoveryEvent {
	t.Helper()
	// Hang watchdog only: the explicit owner's frame orders the phase.
	if err := c.output.SetReadDeadline(time.Now().Add(90 * time.Second)); err != nil {
		t.Fatal(err)
	}
	raw, err := c.reader.ReadFrame()
	var event hardeningRecoveryEvent
	if err != nil || json.Unmarshal(raw, &event) != nil || event.Kind != want {
		t.Fatalf("recovery owner event %s: %v\n%s", want, err, hardeningAssertionLines(c.log.String()))
	}
	return event
}
func (c *hardeningRecoveryOwner) join(t *testing.T) {
	t.Helper()
	defer hardeningPhase(t, "teardown")()
	select {
	case err := <-c.done:
		c.joined = true
		if err != nil || strings.Contains(c.log.String(), "--- SKIP") {
			t.Fatalf("active recovery owner failed: %v\n%s", err, hardeningAssertionLines(c.log.String()))
		}
	case <-time.After(90 * time.Second):
		t.Fatal("hang watchdog: recovery owner did not join")
	}
	t.Log(c.log.String())
}

// Capacity inputs use real create/dispatch paths. Distinct successor engines
// make a refusal meaningful even when another worker continues draining work.
func hardeningCapacitySeed(t *testing.T, b hardeningBinaries) string {
	defer hardeningPhase(t, "setup-capacity")()
	t.Helper()
	f := newHardeningScenario(t, b, 0)
	p, err := weftlocal.New(filepath.Join(f.root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterPluginHandlers(registry, p)
	pluginserver.RegisterDaemonWorkerHandlers(registry, p)
	if _, err := pluginserver.RegisterDaemonSchedulerHandlers(registry, p); err != nil {
		t.Fatal(err)
	}
	invoke := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		return registry.HandleRequest(ctx, "capacity-seed", "daemon", method, params)
	}
	engines := []string{}
	for i := range 8 {
		engines = append(engines, fmt.Sprintf("capacity-%d", i))
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return engines })
	deps := dispatch.Deps{ProjectRoot: f.root, Enqueuer: queue, AdmissionJournal: admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store())}, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: engines[0], ExecutionTimeout: time.Minute}}
	create := func(component string, params map[string]any) string {
		params["action"] = "create"
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = p.HandleRequest(t.Context(), component, raw)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &result) != nil || result.ID == "" {
			t.Fatal("capacity seed identity missing")
		}
		return result.ID
	}
	project := create("projects", map[string]any{"name": "capacity accounting"})
	oracle := struct{ First, Next []string }{}
	db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft", "sdlc.db"))
	for wave := range 2 {
		// The pool queue leases by created_at, which the store records in whole
		// seconds, and then by a random row id. Task priority never reaches the
		// queue row. The successor wave therefore starts only once the store's
		// own clock has left the newest first-wave second.
		for later := wave == 0; !later; {
			if err := db.QueryRowContext(t.Context(), "SELECT datetime('now') > (SELECT max(created_at) FROM task_queue)").Scan(&later); err != nil {
				t.Fatal(err)
			}
			if !later {
				select {
				case <-time.After(10 * time.Millisecond):
				case <-t.Context().Done():
					t.Fatal("capacity store clock did not advance", t.Context().Err())
				}
			}
		}
		for i := range 8 {
			priority := "critical"
			if wave == 1 {
				priority = "low"
			}
			id := hardeningDispatchPrompt(t, deps, create, project, fmt.Sprintf("capacity wave %d worker %d", wave, i), priority, engines[i])
			if wave == 0 {
				oracle.First = append(oracle.First, id)
			} else {
				oracle.Next = append(oracle.Next, id)
			}
		}
	}
	for i := range 8 {
		var ordered bool
		if err := db.QueryRowContext(t.Context(), "SELECT (SELECT created_at FROM task_queue WHERE task_id=?) < (SELECT created_at FROM task_queue WHERE task_id=?)", oracle.First[i], oracle.Next[i]).Scan(&ordered); err != nil || !ordered {
			t.Fatal("capacity successor is not queued after its first-wave task", i, err)
		}
	}
	raw, err := json.Marshal(oracle)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(f.root, "capacity-oracle.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return f.root
}

func hardeningCapacityArm(t *testing.T, b hardeningBinaries) {
	defer hardeningCost(t)()
	root := hardeningCapacitySeed(t, b)
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()

		receipt := runHardeningCompanion(t, b, b.adapter, "TestWorkerHardeningCaptureCompanion", "G", root)
		if receipt.Completed != 8 {
			t.Fatal("capacity completion receipt incomplete")
		}
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()

		raw, err := hardeningReadFile(filepath.Join(root, "capacity-ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ledger struct {
			Workers, Instances, Completed int
			Units                         []struct {
				WorkerID, TaskID, ExecutionID, RunID, LeaseID, Generation string
				Held                                                      bool
				Reports                                                   int
				Drain                                                     *public.ProcessDrain
			}
			Holds []public.WorkerProcessDrainStatus
		}
		if json.Unmarshal(raw, &ledger) != nil || ledger.Workers != 8 || ledger.Instances != 16 || ledger.Completed != 8 || len(ledger.Units) != 12 || len(ledger.Holds) != 4 {
			t.Fatal("capacity ledger incomplete")
		}
		out, err := hardeningRecoveryHost(t, b, root, "worker", "list", "--json")
		if err != nil {
			t.Fatalf("assembled capacity listing failed: %v %s", err, out)
		}
		listed, err := host.DecodeWorkerListResult(out, true)
		if err != nil {
			t.Fatal(err)
		}
		holds := map[string]public.WorkerProcessDrainStatus{}
		for _, w := range listed.Workers {
			for _, h := range w.ProcessDrains {
				key := w.WorkerID + "/" + h.LeaseID
				if _, ok := holds[key]; ok {
					t.Fatal("assembled capacity inventory duplicated a slot")
				}
				holds[key] = h
			}
		}
		db := e2eutil.OpenCapstoneDB(t, filepath.Join(root, ".weft", "sdlc.db"))
		released, held := 0, 0
		for _, unit := range ledger.Units {
			var queueID, status string
			var generation int64
			if err := db.QueryRowContext(t.Context(), "SELECT id,status,lease_generation FROM task_queue WHERE task_id=?", unit.TaskID).Scan(&queueID, &status, &generation); err != nil {
				t.Fatal(err)
			}
			if strconv.FormatInt(generation, 10) != unit.Generation || worker.LeaseID(executor.LeaseRef{Token: queueID, Generation: unit.Generation}) != unit.LeaseID || unit.Reports != 1 {
				t.Fatal("assembled capacity ledger lost acquisition fence")
			}
			key := unit.WorkerID + "/" + unit.LeaseID
			hold, exists := holds[key]
			if unit.Held {
				held++
				if !exists || status != "failed" || hold.State != "held_unknown" || hold.HoldRevision != 1 || hold.HeldAt == nil || hold.ObservedAt.IsZero() || hold.ExecutionCorrelation != "available" || hold.TaskID != unit.TaskID || hold.ExecutionID != unit.ExecutionID || hold.RunID != unit.RunID || !reflect.DeepEqual(hold.Drain, unit.Drain) {
					t.Fatal("assembled capacity inventory omitted held evidence")
				}
			} else {
				released++
				if exists || status != "completed" {
					t.Fatal("assembled capacity unit was neither released nor held exactly once")
				}
			}
		}
		if released != 8 || held != 4 || len(holds) != 4 {
			t.Fatal("assembled capacity partition incomplete")
		}
		raw, err = hardeningReadFile(filepath.Join(root, "capacity-oracle.json"))
		if err != nil {
			t.Fatal(err)
		}
		var oracle struct{ First, Next []string }
		if json.Unmarshal(raw, &oracle) != nil {
			t.Fatal("capacity input oracle missing")
		}
		for i, id := range oracle.Next {
			var status string
			if err := db.QueryRowContext(t.Context(), "SELECT status FROM task_queue WHERE task_id=?", id).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if i%2 == 1 && status != "pending" || i%2 == 0 && status != "completed" {
				t.Fatal("compatible successor did not preserve native capacity decision")
			}
		}
		exits, err := hardeningReadFile(filepath.Join(root, "native-provider-exits"))
		if err != nil || len(strings.Fields(string(exits))) == 0 {
			t.Fatal("assembled capacity native provider exit receipt missing", err)
		}
		for _, status := range strings.Fields(string(exits)) {
			if status != "0" {
				t.Fatal("assembled capacity native provider exited unsuccessfully")
			}
		}
		t.Log("arm=G evidence=Assembled/cli-capacity workers=8 instances=16 acquired=12 released=8 held=4; core-freeze evidence is separate")
	})
}
