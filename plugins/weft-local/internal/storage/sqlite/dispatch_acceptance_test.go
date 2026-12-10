package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
)

type dispatchAcceptancePort interface {
	AcceptDispatch(context.Context, json.RawMessage, json.RawMessage) (hostproto.EnqueueResult, error)
}

func acceptancePort(t *testing.T, s *SQLiteStore) dispatchAcceptancePort {
	t.Helper()
	p, ok := any(s).(dispatchAcceptancePort)
	if !ok {
		t.Fatal("missing guarded acceptance transaction")
	}
	return p
}
func acceptanceFixture(t *testing.T) (*SQLiteStore, daemonproto.DispatchLifecycleOpenParams, daemonproto.DispatchLifecycleOpenResult, json.RawMessage, json.RawMessage) {
	t.Helper()
	s, p := lifecycleFixture(t)
	opened, raw, payload := openAcceptanceFixture(t, s, p)
	return s, p, opened, raw, payload
}

func openAcceptanceFixture(t *testing.T, s *SQLiteStore, p daemonproto.DispatchLifecycleOpenParams) (daemonproto.DispatchLifecycleOpenResult, json.RawMessage, json.RawMessage) {
	t.Helper()
	opened, err := s.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := json.Marshal(map[string]any{"context": map[string]any{"extra": map[string]any{"work_session_id": p.Binding.SessionID}}})
	if err != nil {
		t.Fatal(err)
	}
	run := executor.RunAdmission{RunID: p.Binding.RunID, Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	request, err := json.Marshal(map[string]any{"admission_key": p.Binding.ProviderAdmissionKey, "run_admission": run, "task_id": p.Binding.TaskID, "task_spec": []byte(spec), "required_engine": "codex", "labels": map[string]string{"project_root": p.Binding.RepoRoot}, "contract": map[string]any{"execution_timeout": "30m"}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"run_contract_version": 1, "request": json.RawMessage(request), "available_executors": []string{"codex"}, "expected_dedup_namespace_id": p.ExpectedProviderNamespace, "lifecycle_binding": p.Binding, "lifecycle_handle": opened.Handle, "acceptance_effect_id": "acceptance-effect", "request_digest": digest, "session_ownership_token": p.OwnershipToken})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := queuepayloadspec.Encode(queuepayloadspec.Spec{TaskSpec: spec, RequiredEngine: "codex", Contract: executor.TaskContract{ExecutionTimeout: 30 * time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	return opened, raw, payload
}
func TestDispatchAcceptanceAtomicReplayAfterTaskAndQueueRetirement(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	accepted, err := port.AcceptDispatch(t.Context(), raw, payload)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.LifecycleReceipt == nil || accepted.LifecycleReceipt.Kind != "acceptance" {
		t.Fatal("missing acceptance receipt")
	}
	request, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := json.Marshal(accepted)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hostproto.DecodeGuardedEnqueueResult(result, request); err != nil {
		t.Fatal(err)
	}
	task, err := s.GetTask(t.Context(), p.Binding.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusCancelled)); err != nil {
		t.Fatal(err)
	}
	session, err := s.GetWorkSession(t.Context(), p.Binding.SessionID)
	if err != nil || session.Status != model.WorkSessionStatusCancelled {
		t.Fatalf("accepted unacquired session stranded after terminalization: %v", err)
	}
	if _, err = s.db.Exec(`DELETE FROM task_queue`); err != nil {
		t.Fatal(err)
	}
	replay, err := port.AcceptDispatch(t.Context(), raw, payload)
	again, _ := json.Marshal(replay)
	if err != nil || string(result) != string(again) {
		t.Fatalf("historical receipt replay changed acceptance: %v", err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("receipt replay reinserted queue row: %v", err)
	}
}
func TestDispatchAcceptanceReceiptFailureRollsBackEverything(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	if _, err := s.db.Exec(`CREATE TRIGGER reject_acceptance_receipt BEFORE INSERT ON dispatch_lifecycle_receipts BEGIN SELECT RAISE(ABORT,'injected acceptance failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := port.AcceptDispatch(t.Context(), raw, payload); err == nil {
		t.Fatal("receipt failure ignored")
	}
	var count int
	var state, phase string
	if err := s.db.QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("queue insert escaped rollback: %v", err)
	}
	if err := s.db.QueryRow(`SELECT state FROM dispatch_session_reservations WHERE preparation_id=?`, p.Binding.PreparationID).Scan(&state); err != nil || state != "bound" {
		t.Fatalf("reservation transfer escaped rollback: %v", err)
	}
	if err := s.db.QueryRow(`SELECT phase FROM dispatch_lifecycle_handles`).Scan(&phase); err != nil || phase != "open" {
		t.Fatalf("acceptance phase escaped rollback: %v", err)
	}
}
func TestDispatchAcceptanceTerminalizationFirstRefusesWithoutEffect(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	task, err := s.GetTask(t.Context(), p.Binding.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusCancelled)); err != nil {
		t.Fatal(err)
	}
	_, err = port.AcceptDispatch(t.Context(), raw, payload)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != daemonproto.ErrorKindAdmissionPolicyRefused || refusal.Details["reason"] != "task_state_unavailable" {
		t.Fatalf("ended task accepted or refused without closed policy identity: %v", err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refusal inserted queue row: %v", err)
	}
	session, err := s.GetWorkSession(t.Context(), p.Binding.SessionID)
	if err != nil || session.Status != model.WorkSessionStatusActive {
		t.Fatalf("policy refusal closed preliminary session: %v", err)
	}
}

func TestDispatchAcceptanceReplayDoesNotRequireCurrentExecutorInventory(t *testing.T) {
	s, _, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	if _, err := port.AcceptDispatch(t.Context(), raw, payload); err != nil {
		t.Fatal(err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope["available_executors"] = json.RawMessage(`[]`)
	replay, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = port.AcceptDispatch(t.Context(), replay, payload); err != nil {
		t.Fatalf("current inventory hid durable acceptance: %v", err)
	}
}

func TestDispatchAcceptanceFencesEvenDuplicateAcknowledgement(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	if _, err := port.AcceptDispatch(t.Context(), raw, payload); err != nil {
		t.Fatal(err)
	}
	p.Generation = "2"
	p.ClaimID = "acceptance-recovery"
	head, err := s.OpenDispatchLifecycle(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = port.AcceptDispatch(t.Context(), raw, payload)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("stale acceptance duplicate acknowledged: %v", err)
	}
	var updated map[string]json.RawMessage
	if err = json.Unmarshal(raw, &updated); err != nil {
		t.Fatal(err)
	}
	updated["lifecycle_handle"], err = json.Marshal(head.Handle)
	if err != nil {
		t.Fatal(err)
	}
	current, err := json.Marshal(updated)
	if err != nil {
		t.Fatal(err)
	}
	result, err := port.AcceptDispatch(t.Context(), current, payload)
	if err != nil || result.LifecycleReceipt.AppliedGeneration != "1" {
		t.Fatalf("current fence rewrote original acceptance: %v", err)
	}
}
func TestDispatchAcceptanceRejectsLegacyRowAndChangedMappedPayload(t *testing.T) {
	for _, mode := range []string{"legacy_row", "changed_payload", "wrong_token"} {
		t.Run(mode, func(t *testing.T) {
			s, p, _, raw, payload := acceptanceFixture(t)
			port := acceptancePort(t, s)
			switch mode {
			case "legacy_row":
				envelope, err := hostproto.DecodeGuardedEnqueueParams(raw)
				if err != nil {
					t.Fatal(err)
				}
				facts, err := hostproto.DecodeEnqueueAdmissionFacts(envelope.Request)
				if err != nil {
					t.Fatal(err)
				}
				if err = NewSQLiteTaskLeaser(s.db, "legacy", []string{"codex", "engine"}).Enqueue(t.Context(), QueueTaskRecord{TaskID: p.Binding.TaskID, AdmissionKey: facts.AdmissionKey, Run: facts.Run, ProjectRoot: p.Binding.RepoRoot, RawPayload: payload}); err != nil {
					t.Fatal(err)
				}
			case "changed_payload":
				var mapped queuepayloadspec.Spec
				if err := json.Unmarshal(payload, &mapped); err != nil {
					t.Fatal(err)
				}
				mapped.Contract.ExecutionTimeout = time.Minute
				var err error
				payload, err = queuepayloadspec.Encode(mapped)
				if err != nil {
					t.Fatal(err)
				}
			case "wrong_token":
				var envelope map[string]json.RawMessage
				if err := json.Unmarshal(raw, &envelope); err != nil {
					t.Fatal(err)
				}
				envelope["session_ownership_token"] = json.RawMessage(`"wrong-token"`)
				var err error
				raw, err = json.Marshal(envelope)
				if err != nil {
					t.Fatal(err)
				}
			}
			_, err := port.AcceptDispatch(t.Context(), raw, payload)
			if err == nil {
				t.Fatalf("%s accepted", mode)
			}
			if mode == "legacy_row" {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleConflict {
					t.Fatalf("legacy uncertainty became definite policy refusal: %v", err)
				}
			}
			var count int
			if err = s.db.QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("refusal minted acceptance receipt: %v", err)
			}
		})
	}
}

func TestDispatchAcceptancePreservesPausedAdmissionAndRefusesForeignClaim(t *testing.T) {
	for _, mode := range []string{"paused", "foreign_claim"} {
		t.Run(mode, func(t *testing.T) {
			s, p, _, raw, payload := acceptanceFixture(t)
			port := acceptancePort(t, s)
			task, err := s.GetTask(t.Context(), p.Binding.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "paused" {
				_, err = s.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(task, model.TaskStatusBlocked))
			} else {
				_, err = s.ClaimTaskLifecycle(t.Context(), task.ID, "foreign-worker", &task.UpdatedAt)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = port.AcceptDispatch(t.Context(), raw, payload)
			if mode == "paused" {
				if err != nil {
					t.Fatalf("paused first admission refused: %v", err)
				}
			} else {
				var pe *transport.ProtocolError
				if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindAdmissionPolicyRefused || pe.Details["reason"] != "task_hold_conflict" {
					t.Fatalf("foreign claim was not a definite current-invocation refusal: %v", err)
				}
			}
		})
	}
}

func TestDispatchAcceptanceEffectIdentityCollisionIsTypedConflict(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	port := acceptancePort(t, s)
	otherTask := sessionTask(t, s)
	reserve := reservationParams(t, s, otherTask.ID)
	reserve.PreparationID = "other-preparation"
	grant, err := s.ReserveDispatchSession(t.Context(), reserve)
	if err != nil {
		t.Fatal(err)
	}
	other := p
	other.Binding.TaskID = otherTask.ID
	other.Binding.Scope = "other-scope"
	other.Binding.AdmissionKey = "other-key"
	other.Binding.ProviderAdmissionKey = "other-provider-key"
	other.Binding.RunID = "other-run"
	other.Binding.PreparationID = grant.PreparationID
	other.Binding.SessionID = grant.SessionID
	other.OwnershipToken = grant.OwnershipToken
	opened, err := s.OpenDispatchLifecycle(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	seal := lifecycleApply(t, other, opened.Handle, "seal_rejected")
	seal.EffectID = "acceptance-effect"
	if _, err = s.ApplyDispatchLifecycle(t.Context(), seal, nil); err != nil {
		t.Fatal(err)
	}
	_, err = port.AcceptDispatch(t.Context(), raw, payload)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleConflict {
		t.Fatalf("effect collision escaped as untyped storage failure: %v", err)
	}
}
