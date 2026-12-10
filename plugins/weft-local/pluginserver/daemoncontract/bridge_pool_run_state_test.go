package daemoncontract_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

const poolStateWorkflow = `process: {name: pool-state, version: '1'}
initial: work
states:
 - {name: work, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
`

func TestPoolRunStateWirePersistsCapturedContext(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerRegister, hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex"}, WorkerID: servertest.WorkerID, MaxParallel: 2, Labels: map[string]string{coreworker.ProjectRootLabel: h.Root}}}))
	id := h.SeedTask(json.RawMessage(`{"prompt":"pool state"}`), executor.TaskContract{}, "codex", &executor.WorkflowSpec{ProcessName: "pool-state", ProcessYAML: poolStateWorkflow})
	var lease coreproto.WorkerLeaseResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call(coreproto.MethodWorkerLease, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})), &lease); err != nil {
		t.Fatal(err)
	}
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodDaemonLock, daemonproto.LockParams{TaskID: id, LockerID: servertest.WorkerID}))
	servertest.MustResultBytes(t, h.Call(daemonproto.MethodWorkerAck, hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
	request := map[string]any{"version": 1, "execution_id": lease.ExecutionID, "lease": lease.Run.Lease, "run_binding": lease.Run, "operation": "context"}
	response := h.Call("worker_run_state", request)
	if response.Error != nil {
		t.Fatalf("pool RunState context unavailable: %s: %s", response.Error.Code, response.Error.Message)
	}
	var result struct {
		Context struct {
			Author    string `json:"author_ref"`
			Directory string `json:"session_directory"`
		}
	}
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(h.Root)
	if err != nil {
		t.Fatal(err)
	}
	if result.Context.Author != servertest.WorkerID || result.Context.Directory != filepath.Join(physical, ".weft", "run-sessions", lease.Run.RunID) {
		t.Fatalf("context did not capture executing author/session directory: %s", response.Result)
	}
	if _, err := os.Stat(filepath.Join(h.Root, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("context read initialized RunState: %v", err)
	}
	mutation := executor.RunStateMutation{Kind: "init"}
	request["operation"], request["expected_revision"], request["mutation"], request["digest"] = "apply", 0, mutation, executor.RunStateMutationDigest(0, mutation)
	response = h.Call("worker_run_state", request)
	if response.Error != nil {
		t.Fatalf("pool RunState init refused: %s: %s", response.Error.Code, response.Error.Message)
	}
	delete(request, "expected_revision")
	delete(request, "mutation")
	delete(request, "digest")
	request["operation"], request["run_id"] = "load", lease.Run.RunID
	response = h.Call("worker_run_state", request)
	if response.Error != nil {
		t.Fatalf("pool RunState load refused: %+v", response.Error)
	}
	var loaded struct {
		State executor.RunState `json:"state"`
	}
	if err := json.Unmarshal(response.Result, &loaded); err != nil {
		t.Fatal(err)
	}
	if loaded.State.Revision != 1 || loaded.State.Context.AuthorRef != servertest.WorkerID || loaded.State.Context.Subject.TaskRef != id {
		t.Fatalf("persisted state lost captured context: %+v", loaded.State)
	}
}
