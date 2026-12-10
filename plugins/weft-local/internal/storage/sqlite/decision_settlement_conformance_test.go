package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/daemonproto/settlementtest"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

type nativeSettlementFixture struct {
	store                                 *sqlite.SQLiteStore
	native                                *sqlite.DecisionContextStore
	tasks                                 *service.TaskService
	life                                  daemonproto.DispatchLifecycleBackend
	settle                                daemonproto.DispatchSettlementBackend
	root, path, task, decision, namespace string
	current                               daemonproto.DispatchLifecycleReadParams
}

func newNativeSettlementFixture(t *testing.T) *nativeSettlementFixture {
	t.Helper()
	f := &nativeSettlementFixture{root: t.TempDir(), decision: "target-decision"}
	f.path = filepath.Join(f.root, "native.db")
	if err := f.reopen(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.store.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := f.store.CreateProject(t.Context(), model.CreateProject{Name: "native receipts"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.decision, "other-decision"} {
		task, e := f.tasks.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: id})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.tasks.TransitionTaskAndClearClaim(t.Context(), task.ID, service.TaskClearClaimCommand{Status: model.TaskStatusEscalated, Force: true, ChangedBy: "fixture"}); e != nil {
			t.Fatal(e)
		}
		if id == f.decision {
			f.task = task.ID
		}
		if e = f.store.WithTx(t.Context(), func(tx storage.Store) error {
			return tx.(storage.DecisionRepository).CreateTaskDecision(t.Context(), f.record(task.ID, id))
		}); e != nil {
			t.Fatal(e)
		}
	}
	return f
}
func (f *nativeSettlementFixture) reopen() error {
	if f.store != nil {
		if err := f.store.Close(); err != nil {
			return err
		}
	}
	store, err := storeinit.OpenSQLite(f.path, f.root, false)
	if err != nil {
		return err
	}
	f.store = store.(*sqlite.SQLiteStore)
	f.native = f.store.DecisionContextStore()
	f.tasks = service.NewTaskService(service.DepsFromFullStore(f.store))
	f.life = f.tasks.NewDispatchLifecycleBackend(f.native)
	f.settle = f.native.SettlementBackend()
	contract, err := f.settle.Contract(context.Background())
	f.namespace = contract.ProviderNamespace
	return err
}
func (f *nativeSettlementFixture) record(task, id string) storage.DecisionRecord {
	return storage.DecisionRecord{ProviderNamespace: f.namespace, RepoRoot: f.root, Decision: daemonproto.OutsideDecisionView{ID: id, EntityRef: task, Revision: uuid.NewString(), Origin: "legacy", Question: "Choose a path", Options: []string{"retry"}, Metadata: map[string]string{}, CreatedAt: time.Now().UTC(), ConsumptionState: "unclaimed"}}
}
func (f *nativeSettlementFixture) invoke(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	var out any
	var err error
	switch method {
	case daemonproto.MethodOutsideDecisionContext:
		p, e := daemonproto.DecodeOutsideDecisionContextParams(raw)
		if e != nil {
			return nil, e
		}
		out, err = f.native.Context(ctx, p)
	case daemonproto.MethodOutsideDecisionContract:
		if _, e := daemonproto.DecodeOutsideDecisionContractParams(raw); e != nil {
			return nil, e
		}
		// This isolated driver declares the contract only to select the context
		// conformance mode. It does not advertise production publication support.
		out = daemonproto.OutsideDecisionContractResult{Version: 1, Contract: daemonproto.OutsideDecisionContract, ProviderNamespace: f.namespace, LifecycleContract: daemonproto.DispatchLifecycleContract, SettlementContract: daemonproto.DispatchSettlementContract, Coherence: daemonproto.OutsideDecisionCoherence, Reservation: daemonproto.OutsideDecisionReservation, Publication: daemonproto.OutsideDecisionPublication, OutcomeAuthorization: daemonproto.OutsideDecisionOutcomeAuthorization, Methods: daemonproto.OutsideDecisionMethods()}
	case daemonproto.MethodDispatchSettlementContract, daemonproto.MethodDispatchSettlementRead, daemonproto.MethodDispatchSettlementApply, daemonproto.MethodEscalationListPending:
		p, e := daemonproto.DecodeDispatchSettlementRequest(method, raw)
		if e != nil {
			return nil, e
		}
		switch v := p.(type) {
		case daemonproto.DispatchLifecycleContractParams:
			out, err = f.settle.Contract(ctx)
		case daemonproto.DispatchLifecycleReadParams:
			out, err = f.settle.Read(ctx, v)
		case daemonproto.DispatchSettlementApplyParams:
			out, err = f.settle.Apply(ctx, v)
		case daemonproto.DispatchSettlementPendingParams:
			out, err = f.settle.ListPending(ctx, v)
		}
	default:
		p, e := daemonproto.DecodeDispatchLifecycleRequest(method, raw)
		if e != nil {
			return nil, e
		}
		switch v := p.(type) {
		case daemonproto.DispatchLifecycleContractParams:
			out, err = f.life.Contract(ctx)
		case daemonproto.WorkSessionReserveParams:
			out, err = f.life.Reserve(ctx, v)
		case daemonproto.WorkSessionReleaseParams:
			out, err = f.life.Release(ctx, v)
		case daemonproto.DispatchLifecycleOpenParams:
			var result daemonproto.DispatchLifecycleOpenResult
			result, err = f.life.Open(ctx, v)
			out = result
			if err == nil {
				f.current = daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: result.Binding, Handle: result.Handle, ExpectedProviderNamespace: result.ProviderNamespace}
			}
		case daemonproto.DispatchLifecycleReadParams:
			out, err = f.life.Read(ctx, v)
		case daemonproto.DispatchLifecycleApplyParams:
			out, err = f.life.Apply(ctx, v)
		}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}
func (f *nativeSettlementFixture) fixture() conformancetest.Fixture {
	return conformancetest.Fixture{OutsideDecisionContext: true, TaskID: f.task, EscalationID: f.decision, RepoRoot: f.root, Actor: hostproto.RedispatchClaimant, Invoke: f.invoke,
		BuildAcceptanceRequest: func(_ context.Context, b daemonproto.DispatchLifecycleBinding) (json.RawMessage, error) {
			spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]any{"work_session_id": b.SessionID}}})
			if err != nil {
				return nil, err
			}
			return json.Marshal(dispatch.EnqueueRequest{TaskID: b.TaskID, AdmissionKey: b.ProviderAdmissionKey, Run: executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)}, TaskSpec: spec, RequiredEngine: "fixture", Labels: map[string]string{"project_root": b.RepoRoot}, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m"}})
		},
		Accept: func(ctx context.Context, a conformancetest.Acceptance) (daemonproto.DispatchLifecycleReceipt, error) {
			p := hostproto.EnqueueParams{RunContractVersion: 1, Request: a.Request, AvailableExecutors: []string{"fixture"}, ExpectedDedupNamespaceID: a.ExpectedProviderNamespace, LifecycleBinding: &a.Binding, LifecycleHandle: &a.Handle, AcceptanceEffectID: a.EffectID, RequestDigest: a.RequestDigest, SessionOwnershipToken: a.OwnershipToken}
			raw, err := json.Marshal(p)
			if err != nil {
				return daemonproto.DispatchLifecycleReceipt{}, err
			}
			result, err := f.native.SubmitDispatch(ctx, raw)
			if err != nil {
				return daemonproto.DispatchLifecycleReceipt{}, err
			}
			return *result.LifecycleReceipt, nil
		},
		AcceptedCount: func(ctx context.Context) (int, error) {
			var count int
			err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`).Scan(&count)
			return count, err
		},
	}
}
func (f *nativeSettlementFixture) manual(ctx context.Context) error {
	err := f.store.WithTx(ctx, func(tx storage.Store) error {
		repo := tx.(storage.DecisionRepository)
		record, e := repo.ReadTaskDecision(ctx, f.decision)
		if e != nil {
			return e
		}
		previous := record.Decision.Revision
		now := time.Now().UTC()
		record.Decision.ResolvedAt = &now
		record.Decision.ResolvedBy = "manual"
		record.Decision.Answer = "manual"
		record.Decision.Revision = uuid.NewString()
		return repo.ReplaceTaskDecision(ctx, previous, record)
	})
	if errors.Is(err, model.ErrConflict) {
		return daemonproto.ErrorWithKind("CONFLICT", "decision is reserved", daemonproto.ErrorKindSessionReserved)
	}
	return err
}
func (f *nativeSettlementFixture) terminalize(ctx context.Context) error {
	leaser := sqlite.NewSQLiteTaskLeaser(f.store.DB(), "fixture-worker", []string{"fixture"})
	lease, err := leaser.LeaseTask(ctx)
	if err != nil {
		return err
	}
	if err = leaser.UpdateStatus(ctx, lease.LeaseToken, "completed"); err != nil {
		return err
	}
	_, err = f.store.EndWorkSession(ctx, f.current.Binding.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusEnded})
	return err
}
func nativeSettlementConformance(t *testing.T) settlementtest.Fixture {
	f := newNativeSettlementFixture(t)
	return settlementtest.Fixture{Fixture: f.fixture(), Restart: func(context.Context) error { return f.reopen() }, ManualAnswer: f.manual, Terminalize: f.terminalize,
		AddNext: func(ctx context.Context) error {
			return f.publishNext(ctx)
		},
		Rotate: func(ctx context.Context) error { _, err := f.store.DB().ExecContext(ctx, `VACUUM`); return err },
		InvalidateContext: func(ctx context.Context) error {
			title := "changed context"
			_, err := f.tasks.UpdateData(ctx, f.task, service.TaskDataUpdate{Fields: service.TaskDataFields{Title: &title}})
			return err
		},
		AssertNoReservation: func(ctx context.Context) error {
			var n int
			if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM dispatch_session_reservations`).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				return errors.New("stale reservation left effects")
			}
			return nil
		},
	}
}
func TestNativeSettlementConformance(t *testing.T) {
	settlementtest.RunWithOutsideDecisionContext(t, nativeSettlementConformance)
}
func TestNativeLifecycleConformance(t *testing.T) {
	conformancetest.Run(t, func(t *testing.T, scenario conformancetest.Scenario) conformancetest.Fixture {
		f := newNativeSettlementFixture(t)
		fixture := f.fixture()
		if scenario == conformancetest.ScenarioEnqueue {
			if _, err := f.tasks.TransitionTaskAndClearClaim(t.Context(), f.task, service.TaskClearClaimCommand{Status: model.TaskStatusReadyForImplementation, Force: true}); err != nil {
				t.Fatal(err)
			}
			fixture.EscalationID = ""
		}
		return fixture
	})
}
