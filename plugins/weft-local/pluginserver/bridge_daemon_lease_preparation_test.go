package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/internal/procidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

type preparationBusy struct{}

func (preparationBusy) Error() string { return "injected store contention" }
func (preparationBusy) Code() int     { return 5 }

type preparationFixture struct {
	b                   *daemonWorkerBackend
	store               *sqlite.SQLiteStore
	root, task, session string
}

func newPreparationFixture(t *testing.T) *preparationFixture {
	t.Helper()
	store, root := newEscalateCrashStore(t)
	store.DB().SetMaxOpenConns(1)
	// AC 9 legacy control: these tests intentionally reacquire expired grants.
	b := newEscalateCrashBackend(t, store, root, false)
	project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "lease preparation"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "prepared work", Status: "todo"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: task.ID, AgentID: "author", RepoRoot: root, ExecutionSource: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return &preparationFixture{b, store, root, task.ID, session.ID}
}
func (f *preparationFixture) enqueue(t *testing.T, task string, withSession bool) {
	t.Helper()
	spec := json.RawMessage(`{"prompt":"work"}`)
	if withSession {
		spec = json.RawMessage(fmt.Sprintf(`{"prompt":"work","context":{"extra":{"work_session_id":%q}}}`, f.session))
	}
	payload, err := queuepayload.EncodeQueuePayload(queuepayload.Spec{TaskSpec: spec, RequiredEngine: "engine"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task, Priority: len(task), ProjectRoot: f.root, RawPayload: payload}); err != nil {
		t.Fatal(err)
	}
}
func preparationLease(ctx context.Context, b *daemonWorkerBackend) (daemonproto.WorkerLeaseResult, error) {
	native, originErr := procidentity.ProcessHostIdentity(ctx)
	if originErr != nil {
		return daemonproto.WorkerLeaseResult{}, originErr
	}
	params, _ := json.Marshal(daemonproto.WorkerLeaseParams{RunContractVersion: 1, ProcessDrainVersion: 1, ProcessHost: native})
	raw, err := b.handleLease(ctx, params)
	if err != nil {
		return daemonproto.WorkerLeaseResult{}, err
	}
	return daemonproto.DecodeWorkerLease(raw)
}
func (f *preparationFixture) leased(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM task_queue WHERE status='leased' AND leased_by=?`, f.b.ownerID()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func TestWorkerLeasePreparation(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"decode", "task_read", "bind", "encode"} {
		t.Run(phase, func(t *testing.T) {
			f := newPreparationFixture(t)
			f.enqueue(t, f.task, true)
			before, err := f.store.GetWorkSession(t.Context(), f.session)
			if err != nil {
				t.Fatal(err)
			}
			injected := false
			f.b.leasePreparationProbe = func(at string) error {
				if at == phase {
					injected = true
					return preparationBusy{}
				}
				return nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, err = preparationLease(ctx, f.b)
			if !injected || err == nil {
				t.Fatalf("preparation %s not reached/refused: injected=%t error=%v", phase, injected, err)
			}
			// On the original ordering this observes the committed, orphaned grant.
			if n := f.leased(t); n != 0 {
				t.Errorf("preparation %s left %d rows leased by worker; want zero", phase, n)
			}
			var wire *transport.ProtocolError
			if !errors.As(err, &wire) || wire.Code != "LEASE_PREPARATION_FAILED" {
				t.Errorf("preparation %s returned untyped error: %v", phase, err)
			}
			after, readErr := f.store.GetWorkSession(t.Context(), f.session)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !reflect.DeepEqual(before, after) {
				t.Error("failed preparation changed session")
			}
			f.b.mu.Lock()
			published := len(f.b.executions) != 0 || f.b.executionBindingsRequired
			f.b.mu.Unlock()
			if published {
				t.Error("failed preparation published execution")
			}
			f.b.leasePreparationProbe = nil
			lease, err := preparationLease(ctx, f.b)
			if err != nil || lease.TaskID != f.task {
				t.Fatalf("same candidate not usable after fault: %v", err)
			}
		})
	}
}

func TestWorkerLeasePreparationSingleConnection(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t)
	f.enqueue(t, f.task, true)
	transactions := &uncertainAcquisitionStore{Store: f.store}
	f.b.store = transactions
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	lease, err := preparationLease(ctx, f.b)
	if err != nil {
		t.Fatal("transaction-scoped task read and binding must finish on one connection:", err)
	}
	if transactions.calls != 1 {
		t.Fatalf("grant/binding opened %d transactions; want one", transactions.calls)
	}
	session, err := f.store.GetWorkSession(t.Context(), f.session)
	if err != nil {
		t.Fatal(err)
	}
	if session.Metadata["lease_execution_id"] != lease.ExecutionID {
		t.Fatal("session binding was not committed with grant")
	}
}

func TestWorkerLeasePreparationSessionRollback(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t)
	if err := f.store.MergeWorkSessionMetadata(t.Context(), f.session, map[string]string{"lease_execution_id": "previous-execution"}); err != nil {
		t.Fatal(err)
	}
	before, err := f.store.GetWorkSession(t.Context(), f.session)
	if err != nil {
		t.Fatal(err)
	}
	f.enqueue(t, f.task, true)
	f.b.leasePreparationProbe = func(phase string) error {
		if phase == "bind" {
			return preparationBusy{}
		}
		return nil
	}
	_, err = preparationLease(t.Context(), f.b)
	requireAcquisitionOutcome(t, err, "not_granted", "bind")
	after, err := f.store.GetWorkSession(t.Context(), f.session)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("failed clone/revoke preparation changed original session")
	}
	var count int
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM work_sessions").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("failed preparation persisted %d sessions; want original only", count)
	}
}

type preparationCodedFault int

func (e preparationCodedFault) Error() string { return "private driver detail" }
func (e preparationCodedFault) Code() int     { return int(e) }
func TestWorkerLeasePreparationClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, phase, category string
		cause                 error
	}{
		{"busy", "task_read", "store_busy", preparationCodedFault(5)},
		{"locked", "bind", "store_busy", preparationCodedFault(6)},
		{"extended_busy", "bind", "store_busy", preparationCodedFault(517)},
		{"deadline", "task_read", "deadline_exceeded", fmt.Errorf("read: %w", context.DeadlineExceeded)},
		{"canceled", "bind", "context_canceled", context.Canceled},
		{"storage", "task_read", "storage_error", preparationCodedFault(11)},
		{"decode", "decode", "invalid_lease", errors.New("bad run")},
		{"binding", "bind", "binding_error", errors.New("session mismatch")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := acquisitionFailure(tc.phase, tc.cause, false)
			var facts *daemonproto.LeaseAcquisitionError
			if !errors.As(err, &facts) || facts.Category != tc.category || facts.Phase != tc.phase || facts.Outcome != "not_granted" {
				t.Fatalf("wrong typed cause: %v", err)
			}
			if !errors.Is(err, tc.cause) {
				t.Error("local diagnostic cause lost")
			}
			var wire *transport.ProtocolError
			if !errors.As(err, &wire) {
				t.Fatal("missing serializable protocol error")
			}
			raw, encodeErr := json.Marshal(wire)
			if encodeErr != nil {
				t.Fatal(encodeErr)
			}
			var received transport.ProtocolError
			if err := json.Unmarshal(raw, &received); err != nil {
				t.Fatal(err)
			}
			decoded := daemonproto.DecodeLeaseAcquisitionError(&received)
			if !errors.As(decoded, &facts) || facts.Category != tc.category {
				t.Fatal("wire lost category")
			}
		})
	}
}
func TestWorkerLeasePreparationInvalidDecode(t *testing.T) {
	t.Parallel()
	f := newPreparationFixture(t)
	f.enqueue(t, f.task, true)
	f.b.leasePreparationProbe = func(phase string) error {
		if phase == "decode" {
			_, err := queuepayload.DecodeQueueLease(&sqlite.QueueLeaseRecord{})
			return err
		}
		return nil
	}
	_, err := preparationLease(t.Context(), f.b)
	requireAcquisitionOutcome(t, err, "not_granted", "decode")
	if n := f.leased(t); n != 0 {
		t.Fatalf("invalid decoded Run left %d leased rows", n)
	}
}

func TestStageOverrideWorkerGrant(t *testing.T) {
	f := newPreparationFixture(t)
	const source = "process: {name: test}\ninitial: work\nstates: [{name: work, executor_action: compose}]\n"
	spec := queuepayload.Spec{
		TaskSpec: json.RawMessage(`{"prompt":"work"}`), RequiredEngine: "engine",
		Contract: executor.TaskContract{ExecutionSettingsVersion: executor.StageOverridesVersion},
		Workflow: &executor.WorkflowSpec{ProcessYAML: source, StageOverrides: process.StageOverrides{"work": {Options: map[string]string{"effort": "high"}}}},
	}
	raw, err := queuepayload.EncodeQueuePayload(spec)
	if err != nil {
		t.Fatal(err)
	}
	err = f.b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: f.task, ProjectRoot: f.root, RawPayload: raw})
	if err != nil {
		t.Fatal(err)
	}
	binding := f.b.snapshotBinding()
	_, err = f.b.leasePrepared(t.Context(), binding, 1)
	requireAcquisitionOutcome(t, err, "not_granted", "decode")
	if f.leased(t) != 0 {
		t.Fatal("legacy worker received patched grant")
	}
	binding.stageOverrides = true
	raw, err = f.b.leasePrepared(t.Context(), binding, 1)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := daemonproto.DecodeWorkerLease(raw)
	if err != nil || !reflect.DeepEqual(spec.Workflow, grant.Workflow) || grant.Contract.ExecutionSettingsVersion != executor.StageOverridesVersion {
		t.Fatalf("lost patched workflow: %+v %v", grant, err)
	}
}
