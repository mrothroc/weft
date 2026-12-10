package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

// fifoQueue now drives the real provider queue. The command's existing lease
// assertions observe actual provider authority rather than a tokenless FIFO.
type fifoQueue struct {
	client *mcp.ProtocolEnqueuer
	invoke mcp.DaemonInvoke
	next   int
	path   string
}

func (*fifoQueue) Enqueue(context.Context, mcp.LocalQueueSpec) error {
	return errors.New("retired queue ingress reached")
}
func (q *fifoQueue) LifecycleBackend(ctx context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.client.LifecycleBackend(ctx)
}
func (q *fifoQueue) ValidateLifecycleContract(ctx context.Context) error {
	return q.client.ValidateLifecycleContract(ctx)
}
func (q *fifoQueue) SubmissionDedupContract(ctx context.Context) (dispatch.SubmissionDedupAttestation, error) {
	return q.client.SubmissionDedupContract(ctx)
}
func (q *fifoQueue) SubmitDispatch(ctx context.Context, raw json.RawMessage) (hostproto.EnqueueResult, error) {
	params, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	response, err := q.invoke(ctx, hostproto.MethodEnqueue, raw)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return hostproto.DecodeGuardedEnqueueResult(response, params)
}
func (q *fifoQueue) lease() (*executor.TaskLease, error) {
	params, err := json.Marshal(hostproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: "roundtrip-worker", Engines: []string{"codex"}, MaxParallel: 1, Version: "1.0"}})
	if err != nil {
		return nil, err
	}
	if _, err = q.invoke(context.Background(), hostproto.MethodWorkerRegister, params); err != nil {
		return nil, err
	}
	native, err := procidentity.ProcessHostIdentity(context.Background())
	if err != nil {
		return nil, err
	}
	selection, err := json.Marshal(daemonproto.WorkerLeaseParams{RunContractVersion: hostproto.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: native})
	if err != nil {
		return nil, err
	}
	raw, err := q.invoke(context.Background(), daemonproto.MethodWorkerLease, selection)
	if err != nil {
		return nil, err
	}
	lease, err := daemonproto.DecodeWorkerLeaseForRecovery(raw)
	if err != nil {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if lease.ProcessHost != native {
		return nil, errors.New("provider changed native process origin")
	}
	converted := lease.ToTaskLease()
	return &converted, nil
}
func newDispatchProviderQueue(t *testing.T, root, taskID string) *fifoQueue {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	binary := filepath.Join(filepath.Dir(source), "../plugin/bundled/staged/weft-local/bin/weft-local")
	tr := plugin.NewStdioTransportNamed(binary, "dispatch-roundtrip")
	path := filepath.Join(t.TempDir(), "sdlc.db")
	tr.SetEnv("HOME", t.TempDir())
	tr.SetEnv("WEFT_HOME", t.TempDir())
	tr.SetEnv("WEFT_PROJECT_ROOT", root)
	tr.SetEnv("WEFT_DB", path)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err := plugin.ExchangeHandshake(tr, slog.Default(), 10*time.Second); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	q := &fifoQueue{path: path}
	q.invoke = func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		q.next++
		response, err := tr.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: "daemon", Method: method, Params: params, RequestID: fmt.Sprintf("roundtrip-%d", q.next)})
		if err != nil {
			return nil, err
		}
		return hostproto.DecodeDaemonResponse(method, response)
	}
	seedDispatchProviderProject(t, tr.Send, "roundtrip")
	q.client = mcp.NewProtocolEnqueuer(q.invoke, func() []string { return []string{"codex"} })
	if err := q.client.ValidateRunContract(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	now := timefmt.Format(time.Now())
	if _, err = db.Exec("UPDATE projects SET id='roundtrip-project', created_at=?, updated_at=? WHERE name='roundtrip'", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES(?,'roundtrip-project','dispatch round-trip',?,?)", taskID, now, now); err != nil {
		t.Fatal(err)
	}
	return q
}

// Seed the fixture through a mutation before the contract reads the persisted
// queue namespace. The SQL setup can then assign stable fixture identifiers.
func seedDispatchProviderProject(t *testing.T, send func(context.Context, *plugin.Request) (*plugin.Response, error), name string) {
	t.Helper()
	params, err := json.Marshal(plugin.EntityRequest{Entity: "projects", Body: map[string]string{"name": name}})
	if err != nil {
		t.Fatal(err)
	}
	response, err := send(t.Context(), &plugin.Request{Type: plugin.TypeRequest, Component: "storage", Method: "create", Params: params, RequestID: "seed-dispatch-project"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Error != nil {
		t.Fatal(response.Error)
	}
}
