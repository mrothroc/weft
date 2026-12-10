package enginematching

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func workerConfig(engine string) string {
	return fmt.Sprintf("max_concurrent: 1\nexecutors:\n  - name: %s\n    adapter: %s\n    max_concurrent: 1\nworker:\n  poll_interval: 50ms\n  backoff_max: 100ms\n", engine, engine)
}

type queueState struct {
	Status              string
	Owner               sql.NullString
	Generation, Attempt int64
}

func TestWorkerEngineMatching(t *testing.T) {
	// This ordinary test always uses TestMain's source-built host at both ends.
	t.Setenv("WEFT_CAPSTONE_BINARY", "")
	// Strict catalog loading happens during MCP boot. Install both executable
	// fixtures and notifier shims before constructing the local-worker environment.
	bin := t.TempDir()
	piScript := `#!/bin/sh
set -eu
inv=$(mktemp -d "$E2E_ENGINE_BARRIER/inv.XXXXXX")
printf '%s\n' "$*" > "$inv/input"
touch "$inv/ready"
i=0
while [ ! -f "$inv/release" ] && [ ! -f "$E2E_ENGINE_BARRIER/release-all" ]; do
 i=$((i+1)); if [ "$i" -ge 450 ]; then exit 7; fi
 sleep 0.1
done
` + executortest.PiStreamScript(executortest.PiSuccess("simulated success"))
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(bin, "pi"), []byte(piScript), 0700)
	e2eutil.WriteFakeCodex(t, filepath.Join(bin, "codex"))
	for _, name := range []string{"osascript", "notify-send"} {
		e2eutil.WorkerConcurrencyWrite(t, filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0700)
	}
	path := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, workerConfig("pi"), "PATH="+path, "WEFT_BUNDLED_PLUGIN_CACHE=")
	env.WriteSingleStageWorkflow(t)
	env.PathEnv = bin + string(os.PathListSeparator) + env.PathEnv
	spool := e2eutil.InstallWorkerConcurrencyDiagnostics(t, env)
	project := env.CreateProject(t, "engine matching")
	codex := env.CreateTask(t, project, "incompatible work", "LOCAL_WORKER_SUCCESS")
	pi := env.CreateTask(t, project, "compatible work", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, codex, "codex")
	env.EnqueueTask(t, pi, "pi")
	read := func(id string) queueState {
		t.Helper()
		var state queueState
		if err := env.DB.QueryRow(`SELECT status,leased_by,lease_generation,run_attempt FROM task_queue WHERE task_id=?`, id).Scan(&state.Status, &state.Owner, &state.Generation, &state.Attempt); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := read(codex)
	if before.Status != "pending" || before.Attempt != 0 || before.Generation != 0 {
		t.Fatalf("dispatch did not create pending admission: %+v", before)
	}
	retained := func() {
		t.Helper()
		if after := read(codex); after != before {
			t.Fatalf("pi-inventory worker consumed incompatible codex row: before=%+v after=%+v", before, after)
		}
	}
	barrier := t.TempDir()
	binary := e2eutil.HeadBinary(t, "engine matching worker")
	worker := e2eutil.StartWorkerConcurrencyEpoch(t, binary, env, "pi", false, "E2E_ENGINE_BARRIER="+barrier)
	registration := func(epoch *e2eutil.WorkerConcurrencyEpoch, want string) {
		t.Helper()
		e2eutil.WorkerConcurrencyWait(t, "accepted engine inventory not captured", func() bool {
			provider := e2eutil.WorkerConcurrencyRegistration(t, spool, epoch.Entry.WorkerID, false)
			if provider.PID == 0 {
				return false
			}
			params, err := daemonproto.DecodeWorkerRegisterParams(provider.Request.Params)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(params.Identity.Engines, []string{want}) {
				t.Fatalf("actual registered engines=%v want [%s]", params.Identity.Engines, want)
			}
			return true
		})
	}
	registration(worker, "pi")
	waitPi := func(id string, count int) []string {
		t.Helper()
		var inv []string
		e2eutil.WorkerConcurrencyWait(t, "compatible engine did not start", func() bool {
			retained()
			inv = e2eutil.WorkerConcurrencyInvocations(t, barrier)
			state := read(id)
			return len(inv) == count && state.Status == "leased" && state.Owner.String == worker.Entry.WorkerID
		})
		return inv
	}
	held := waitPi(pi, 1)
	e2eutil.WorkerConcurrencyWrite(t, filepath.Join(held[0], "release"), nil, 0600)
	env.WaitForQueueStatus(t, pi, "completed", e2eutil.WorkerTerminalTimeout)
	// A second positive execution proves a subsequent lease poll, not merely a
	// heartbeat on a worker that might have stopped acquiring after its first run.
	sentinel := env.CreateTask(t, project, "subsequent poll", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, sentinel, "pi")
	held = waitPi(sentinel, 2)
	for _, dir := range held {
		e2eutil.WorkerConcurrencyWrite(t, filepath.Join(dir, "release"), nil, 0600)
	}
	env.WaitForQueueStatus(t, sentinel, "completed", e2eutil.WorkerTerminalTimeout)
	retained()
	worker.Stop()
	e2eutil.WriteDaemonConfig(t, env.Root, e2eutil.WorkerFixtureEnvConfig(t, workerConfig("codex")))
	correct := e2eutil.StartWorkerConcurrencyEpoch(t, binary, env, "codex", false)
	registration(correct, "codex")
	env.WaitForQueueStatus(t, codex, "completed", e2eutil.WorkerTerminalTimeout)
	final := read(codex)
	if final.Owner.String != correct.Entry.WorkerID || final.Generation != 1 || final.Attempt != 1 {
		t.Fatalf("retained work not acquired exactly once by matching worker: %+v", final)
	}
	correct.Stop()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("private host sha256=%x; diagnostic launcher attributed staged provider separately", sha256.Sum256(data))
}
