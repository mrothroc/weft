package service

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type contextLifecycleFixture struct {
	svc     *TaskService
	store   *pluginsqlite.SQLiteStore
	native  *pluginsqlite.DecisionContextStore
	backend daemonproto.DispatchLifecycleBackend
	context daemonproto.OutsideDecisionContextParams
	reserve daemonproto.WorkSessionReserveParams
	binding daemonproto.DispatchLifecycleOpenParams
	handle  daemonproto.DispatchLifecycleHandle
}

func nativeContextFixture(t *testing.T) *contextLifecycleFixture {
	t.Helper()
	svc, s := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, s), Title: "native decision task"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = svc.TransitionTaskAndClearClaim(t.Context(), task.ID, TaskClearClaimCommand{Status: model.TaskStatusEscalated, Force: true, Reason: "decision required"})
	if err != nil {
		t.Fatal(err)
	}
	native := s.DecisionContextStore()
	contract, err := native.DispatchAcceptanceContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	root := s.WorkflowProjectRoot()
	record := storage.DecisionRecord{ProviderNamespace: contract.ProviderNamespace, RepoRoot: root, Decision: daemonproto.OutsideDecisionView{ID: "native-decision", EntityRef: task.ID, Revision: "question-original", Origin: "legacy", Question: "Which path?", Options: []string{"retry"}, Metadata: map[string]string{}, CreatedAt: time.Now().UTC(), ConsumptionState: "unclaimed"}}
	if err = s.WithTx(t.Context(), func(tx storage.Store) error {
		return tx.(storage.DecisionRepository).CreateTaskDecision(t.Context(), record)
	}); err != nil {
		t.Fatal(err)
	}
	f := &contextLifecycleFixture{svc: svc, store: s, native: native, backend: svc.NewDispatchLifecycleBackend(native), context: daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, RepoRoot: root, EntityRef: task.ID}}
	f.reserve = f.freshReserve(t, "native-preparation")
	return f
}
func (f *contextLifecycleFixture) freshReserve(t *testing.T, id string) daemonproto.WorkSessionReserveParams {
	t.Helper()
	snapshot, err := f.native.Context(t.Context(), f.context)
	if err != nil || !snapshot.RedispatchEligible {
		t.Fatal("fresh context", err, snapshot)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeOutsideDecisionContextResult(raw); err != nil {
		t.Fatal(err)
	}
	return daemonproto.WorkSessionReserveParams{Version: 1, ExpectedProviderNamespace: snapshot.ProviderNamespace, PreparationID: id, Begin: daemonproto.DispatchSessionBegin{TaskID: snapshot.EntityRef, RepoRoot: snapshot.RepoRoot, AgentID: "fixture", ExecutionSource: "redispatch", Metadata: map[string]string{"settlement_contract": daemonproto.DispatchSettlementContract, "escalation_id": snapshot.Decisions[0].ID, "escalation_revision": snapshot.Decisions[0].Revision, daemonproto.OutsideDecisionContextRevision: snapshot.ContextRevision}}}
}
func (f *contextLifecycleFixture) open(t *testing.T) {
	t.Helper()
	grant, err := f.backend.Reserve(t.Context(), f.reserve)
	if err != nil {
		t.Fatal(err)
	}
	f.binding = daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: daemonproto.DispatchLifecycleBinding{AuthorityID: "native-authority", Scope: "fixture", AdmissionKey: "operation-key", ProviderAdmissionKey: "opaque-provider-key", RunID: "native-run", InputDigest: strings.Repeat("a", 64), TaskID: f.context.EntityRef, EscalationID: "native-decision", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: f.context.RepoRoot}, Generation: "1", ClaimID: "native-claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: grant.ProviderNamespace}
	opened, err := f.backend.Open(t.Context(), f.binding)
	if err != nil {
		t.Fatal(err)
	}
	f.handle = opened.Handle
}
func (f *contextLifecycleFixture) apply(t *testing.T, kind string) (daemonproto.DispatchLifecycleApplyResult, error) {
	t.Helper()
	c := daemonproto.DispatchLifecycleCommand{Kind: kind}
	if kind == "reopen" || kind == "restore" {
		actor, reason := hostproto.RedispatchClaimant, "native retry"
		c.Actor = &actor
		c.Reason = &reason
	}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(f.binding.Binding, c)
	if err != nil {
		t.Fatal(err)
	}
	return f.backend.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: f.binding.Binding, Handle: f.handle, ExpectedProviderNamespace: f.binding.ExpectedProviderNamespace, EffectID: "native-" + kind, Command: c, CommandDigest: digest})
}
func (f *contextLifecycleFixture) enqueue(t *testing.T) json.RawMessage {
	t.Helper()
	b := f.binding.Binding
	spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]any{"work_session_id": b.SessionID}}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(map[string]any{"admission_key": b.ProviderAdmissionKey, "run_admission": executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Now().UTC()}, "task_id": b.TaskID, "task_spec": []byte(spec), "required_engine": "engine", "labels": map[string]string{"project_root": b.RepoRoot}, "contract": map[string]any{"execution_timeout": "1m"}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{"engine"}, ExpectedDedupNamespaceID: f.binding.ExpectedProviderNamespace, LifecycleBinding: &b, LifecycleHandle: &f.handle, AcceptanceEffectID: "native-acceptance", RequestDigest: digest, SessionOwnershipToken: f.binding.OwnershipToken})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestDecisionContextTypedReopenAndAcceptance(t *testing.T) {
	f := nativeContextFixture(t)
	stale := f.reserve
	title := "updated before reservation"
	if _, err := f.svc.UpdateData(t.Context(), f.context.EntityRef, TaskDataUpdate{Fields: TaskDataFields{Title: &title}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.backend.Reserve(t.Context(), stale); err == nil {
		t.Fatal("stale task snapshot reserved")
	}
	f.reserve = f.freshReserve(t, "native-preparation")
	f.open(t)
	original, err := f.backend.Reserve(t.Context(), f.reserve)
	if err != nil || original.SessionID != f.binding.Binding.SessionID {
		t.Fatal("reservation replay", err)
	}
	if _, err = f.apply(t, "reopen"); err != nil {
		t.Fatal("typed reopen", err)
	}
	current, err := f.store.GetTask(t.Context(), f.context.EntityRef)
	if err != nil || current.Status != model.TaskStatusInProgress || current.ClaimedBy != hostproto.RedispatchClaimant {
		t.Fatal("typed task command not used", err)
	}
	if _, err = f.apply(t, "reopen"); err != nil {
		t.Fatal("reopen replay", err)
	}
	raw := f.enqueue(t)
	accepted, err := f.native.SubmitDispatch(t.Context(), raw)
	if err != nil {
		t.Fatal("guarded native acceptance", err)
	}
	replay, err := f.native.SubmitDispatch(t.Context(), raw)
	if err != nil || !reflect.DeepEqual(accepted, replay) {
		t.Fatal("acceptance replay changed original receipt", err)
	}
	view, err := f.native.Context(t.Context(), f.context)
	if err != nil || view.RedispatchEligible || view.Decisions[0].ConsumptionState != "accepted" {
		t.Fatal("irreversible consumption not observed", err, view)
	}
	if _, err = f.native.ReleaseDispatchSession(t.Context(), daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: f.reserve.PreparationID, SessionID: f.binding.Binding.SessionID, OwnershipToken: f.binding.OwnershipToken, ExpectedProviderNamespace: f.context.ExpectedProviderNamespace}); err == nil {
		t.Fatal("accepted decision released")
	}
	if _, err = f.svc.TransitionTask(t.Context(), f.context.EntityRef, TaskTransitionCommand{Status: model.TaskStatusCancelled, Force: true}); !errors.Is(err, model.ErrConflict) {
		t.Fatal("force stole accepted decision", err)
	}
	var permits int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM decision_consumption_claims WHERE write_permit<>0`).Scan(&permits); err != nil || permits != 0 {
		t.Fatal("writer permit leaked", err)
	}
}

func TestDecisionContextUnacceptedRestoreAbandon(t *testing.T) {
	f := nativeContextFixture(t)
	f.open(t)
	for _, kind := range []string{"reopen", "seal_rejected", "restore", "abandon"} {
		if _, err := f.apply(t, kind); err != nil {
			t.Fatal(kind, err)
		}
	}
	snapshot, err := f.native.Context(t.Context(), f.context)
	if err != nil || !snapshot.RedispatchEligible || snapshot.Decisions[0].ConsumptionState != "unclaimed" {
		t.Fatal("abandon did not relinquish its claim", err, snapshot)
	}
	next := f.freshReserve(t, "next-preparation")
	if _, err = f.backend.Reserve(t.Context(), next); err != nil {
		t.Fatal("fresh successor reservation refused", err)
	}
}

func TestDecisionClaimCompetingWriters(t *testing.T) {
	cases := []string{"data", "combined", "force", "claim", "batch", "task_delete", "question_edit", "question_delete", "question_import", "session", "project_cascade", "other_reservation"}
	for _, stage := range []string{"reserved", "accepted"} {
		for _, name := range cases {
			t.Run(stage+"/"+name, func(t *testing.T) {
				f := nativeContextFixture(t)
				if _, err := f.backend.Reserve(t.Context(), f.reserve); err != nil {
					t.Fatal(err)
				}
				if stage == "accepted" {
					f.open(t)
					if _, err := f.apply(t, "reopen"); err != nil {
						t.Fatal(err)
					}
					if _, err := f.native.SubmitDispatch(t.Context(), f.enqueue(t)); err != nil {
						t.Fatal(err)
					}
				}
				before, err := f.store.GetTask(t.Context(), f.context.EntityRef)
				if err != nil {
					t.Fatal(err)
				}
				title := "competing change"
				switch name {
				case "data":
					_, err = f.svc.UpdateData(t.Context(), before.ID, TaskDataUpdate{Fields: TaskDataFields{Title: &title}})
				case "combined":
					status := model.TaskStatusCancelled
					_, err = f.svc.UpdateAndTransition(t.Context(), before.ID, TaskUpdateCommand{Fields: TaskDataFields{Title: &title}, Status: &status, Force: true})
				case "force":
					_, err = f.svc.TransitionTask(t.Context(), before.ID, TaskTransitionCommand{Status: model.TaskStatusCancelled, Force: true})
				case "claim":
					_, err = f.store.ClaimTaskLifecycle(t.Context(), before.ID, "foreign-owner", &before.UpdatedAt)
				case "batch":
					_, err = f.store.BatchUpdateTasks(t.Context(), model.BatchTaskFilter{IDs: []string{before.ID}}, model.BatchTaskUpdate{AssignedTo: &title})
				case "task_delete":
					err = f.svc.Delete(t.Context(), before.ID)
				case "question_edit", "question_import":
					err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
						repo := tx.(storage.DecisionRepository)
						record, e := repo.ReadTaskDecision(t.Context(), "native-decision")
						if e != nil {
							return e
						}
						if name == "question_import" {
							record.Decision.ID = "imported-question"
							return repo.CreateTaskDecision(t.Context(), record)
						}
						original := record.Decision.Revision
						record.Decision.Revision = "changed-revision"
						record.Decision.Question = title
						return repo.ReplaceTaskDecision(t.Context(), original, record)
					})
				case "question_delete":
					_, err = f.store.DB().Exec(`DELETE FROM task_decisions WHERE id='native-decision'`)
				case "session":
					_, err = f.store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: before.ID, RepoRoot: f.context.RepoRoot, AgentID: "foreign-owner", ExecutionSource: "manual"})
				case "project_cascade":
					err = f.store.DeleteProject(t.Context(), before.ProjectID)
				case "other_reservation":
					rival := f.reserve
					rival.PreparationID = "foreign-preparation"
					_, err = f.backend.Reserve(t.Context(), rival)
				}
				if err == nil {
					t.Fatal("competing writer accepted")
				}
				after, e := f.store.GetTask(t.Context(), before.ID)
				if e != nil || !reflect.DeepEqual(before, after) {
					t.Fatal("refused writer changed task", e)
				}
				var question string
				if e = f.store.DB().QueryRow(`SELECT json_extract(record,'$.decision.question') FROM task_decisions WHERE id='native-decision'`).Scan(&question); e != nil || question != "Which path?" {
					t.Fatal("refused writer changed decision", e)
				}
			})
		}
	}
}

func TestDecisionContextReleaseAndLegacyIsolation(t *testing.T) {
	f := nativeContextFixture(t)
	first, err := f.backend.Reserve(t.Context(), f.reserve)
	if err != nil {
		t.Fatal(err)
	}
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: first.PreparationID, SessionID: first.SessionID, OwnershipToken: first.OwnershipToken, ExpectedProviderNamespace: first.ProviderNamespace}
	wrong := release
	wrong.OwnershipToken = "wrong-owner"
	if _, err = f.backend.Release(t.Context(), wrong); err == nil {
		t.Fatal("foreign owner released decision")
	}
	if _, err = f.store.ReleaseDispatchSession(t.Context(), release); err == nil {
		t.Fatal("legacy route bypassed native claim transition")
	}
	if _, err = f.backend.Release(t.Context(), release); err != nil {
		t.Fatal(err)
	}
	if _, err = f.backend.Release(t.Context(), release); err != nil {
		t.Fatal("release replay", err)
	}
	title := "updated after release"
	if _, err = f.svc.UpdateData(t.Context(), f.context.EntityRef, TaskDataUpdate{Fields: TaskDataFields{Title: &title}}); err != nil {
		t.Fatal("unclaimed positive control", err)
	}
	fresh := f.freshReserve(t, "successor-preparation")
	if _, err = f.backend.Reserve(t.Context(), fresh); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionAcceptanceFailureRollsBackClaimAndReceipt(t *testing.T) {
	f := nativeContextFixture(t)
	f.open(t)
	if _, err := f.apply(t, "reopen"); err != nil {
		t.Fatal(err)
	}
	raw := f.enqueue(t)
	if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_native_acceptance BEFORE UPDATE OF state ON decision_consumption_claims WHEN NEW.state='accepted' BEGIN SELECT RAISE(ABORT,'fixture acceptance failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.native.SubmitDispatch(t.Context(), raw); err == nil {
		t.Fatal("acceptance acknowledged despite claim failure")
	}
	for _, query := range []string{`SELECT count(*) FROM task_queue`, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`} {
		var count int
		if err := f.store.DB().QueryRow(query).Scan(&count); err != nil || count != 0 {
			t.Fatal("partial acceptance commit", err)
		}
	}
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM decision_consumption_claims`).Scan(&state); err != nil || state != "bound" {
		t.Fatal("consumption advanced without receipt", err)
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER refuse_native_acceptance`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.native.SubmitDispatch(t.Context(), raw); err != nil {
		t.Fatal("fresh retry", err)
	}
}

func TestDecisionAcceptanceRejectsChangedReservedContext(t *testing.T) {
	for _, kind := range []string{"task", "decision"} {
		t.Run(kind, func(t *testing.T) {
			f := nativeContextFixture(t)
			f.open(t)
			if _, err := f.apply(t, "reopen"); err != nil {
				t.Fatal(err)
			}
			raw := f.enqueue(t)
			// Remove only the competing-writer guard in this temporary fixture. This
			// proves acceptance itself validates the reserved context independently.
			if kind == "task" {
				if _, err := f.store.DB().Exec(`DROP TRIGGER decision_claim_task_update`); err != nil {
					t.Fatal(err)
				}
				title := "intervening task change"
				if _, err := f.svc.UpdateData(t.Context(), f.context.EntityRef, TaskDataUpdate{Fields: TaskDataFields{Title: &title}}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.store.DB().Exec(`DROP TRIGGER decision_claim_question_update`); err != nil {
					t.Fatal(err)
				}
				if err := f.store.WithTx(t.Context(), func(tx storage.Store) error {
					repo := tx.(storage.DecisionRepository)
					d, e := repo.ReadTaskDecision(t.Context(), "native-decision")
					if e != nil {
						return e
					}
					old := d.Decision.Revision
					d.Decision.Revision = "intervening-revision"
					d.Decision.Question = "changed question"
					return repo.ReplaceTaskDecision(t.Context(), old, d)
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.native.SubmitDispatch(t.Context(), raw); err == nil {
				t.Fatal("stale reserved context accepted")
			}
			for _, query := range []string{`SELECT count(*) FROM task_queue`, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`} {
				var count int
				if err := f.store.DB().QueryRow(query).Scan(&count); err != nil || count != 0 {
					t.Fatal("stale acceptance left effects", err)
				}
			}
		})
	}
}
