package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestDispatchLifecycleServiceReopenRestoreReceiptAudit(t *testing.T) {
	svc, s := newPluginTestTaskService(t)
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, s), Title: "receipt lifecycle"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.TransitionTaskAndClearClaim(t.Context(), task.ID, TaskClearClaimCommand{Status: model.TaskStatusEscalated, Force: true, Reason: "initial escalation"}); err != nil {
		t.Fatal(err)
	}
	factory, ok := any(svc).(interface {
		NewDispatchLifecycleBackend(storage.Store) daemonproto.DispatchLifecycleBackend
	})
	if !ok {
		t.Fatal("task service lacks transactional dispatch lifecycle backend")
	}
	backend := factory.NewDispatchLifecycleBackend(s)
	namespace, err := s.DB().Query(`SELECT 'weft-local-sqlite:v1:'||value FROM _weft_meta WHERE key='adhoc_store_id'`)
	if err != nil {
		t.Fatal(err)
	}
	var ns string
	if !namespace.Next() {
		t.Fatal("missing lineage")
	}
	if err = namespace.Scan(&ns); err != nil {
		t.Fatal(err)
	}
	if err = namespace.Close(); err != nil {
		t.Fatal(err)
	}
	reserve := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: t.TempDir(), AgentID: "daemon", ExecutionSource: "redispatch", Metadata: map[string]string{"escalation_id": "escalation"}}}
	grant, err := backend.Reserve(t.Context(), reserve)
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "key", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("b", 64), TaskID: task.ID, EscalationID: "escalation", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: reserve.Begin.RepoRoot}, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: ns}
	opened, err := backend.Open(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(kind string) daemonproto.DispatchLifecycleApplyResult {
		t.Helper()
		c := daemonproto.DispatchLifecycleCommand{Kind: kind}
		if kind == "reopen" || kind == "restore" {
			actor, reason := hostproto.RedispatchClaimant, "recorded retry"
			c.Actor = &actor
			c.Reason = &reason
		}
		digest, e := daemonproto.DispatchLifecycleCommandDigest(p.Binding, c)
		if e != nil {
			t.Fatal(e)
		}
		request := daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: p.Binding, Handle: opened.Handle, ExpectedProviderNamespace: ns, EffectID: "effect-" + kind, CommandDigest: digest, Command: c}
		first, e := backend.Apply(t.Context(), request)
		if e != nil {
			t.Fatal(e)
		}
		var before int
		if e = s.DB().QueryRow(`SELECT count(*) FROM task_status_log WHERE task_id=?`, task.ID).Scan(&before); e != nil {
			t.Fatal(e)
		}
		replay, e := backend.Apply(t.Context(), request)
		a, _ := json.Marshal(first)
		b, _ := json.Marshal(replay)
		if e != nil || string(a) != string(b) {
			t.Fatalf("effect replay changed receipt: %v", e)
		}
		var after int
		if e = s.DB().QueryRow(`SELECT count(*) FROM task_status_log WHERE task_id=?`, task.ID).Scan(&after); e != nil || after != before {
			t.Fatalf("duplicate emitted status history: %v", e)
		}
		return first
	}
	if _, err = s.DB().Exec(`CREATE TRIGGER refuse_dispatch_effect BEFORE INSERT ON dispatch_lifecycle_receipts BEGIN SELECT RAISE(ABORT,'injected effect receipt failure'); END`); err != nil {
		t.Fatal(err)
	}
	firstActor, firstReason := hostproto.RedispatchClaimant, "recorded retry"
	firstCommand := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Actor: &firstActor, Reason: &firstReason}
	firstDigest, err := daemonproto.DispatchLifecycleCommandDigest(p.Binding, firstCommand)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backend.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: p.Binding, Handle: opened.Handle, ExpectedProviderNamespace: ns, EffectID: "effect-reopen", CommandDigest: firstDigest, Command: firstCommand}); err == nil {
		t.Fatal("reopen ignored receipt failure")
	}
	unchanged, err := s.GetTask(t.Context(), task.ID)
	if err != nil || unchanged.Status != model.TaskStatusEscalated {
		t.Fatalf("receipt failure committed task mutation: %v", err)
	}
	if _, err = s.DB().Exec(`DROP TRIGGER refuse_dispatch_effect`); err != nil {
		t.Fatal(err)
	}
	apply("reopen")
	current, err := s.GetTask(t.Context(), task.ID)
	if err != nil || current.Status != model.TaskStatusInProgress || current.ClaimedBy != hostproto.RedispatchClaimant {
		t.Fatalf("reopen did not use typed task command: %v", err)
	}
	if _, err = svc.TransitionTaskAndClearClaim(t.Context(), task.ID, TaskClearClaimCommand{Status: model.TaskStatusCancelled, Force: true, Reason: "competing operator"}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("force stole receipt task owner: %v", err)
	}
	apply("seal_rejected")
	if _, err = s.DB().Exec(`CREATE TRIGGER refuse_dispatch_restore_audit BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(ABORT,'injected audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	actor, reason := hostproto.RedispatchClaimant, "recorded retry"
	command := daemonproto.DispatchLifecycleCommand{Kind: "restore", Actor: &actor, Reason: &reason}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(p.Binding, command)
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: p.Binding, Handle: opened.Handle, ExpectedProviderNamespace: ns, EffectID: "effect-restore", CommandDigest: digest, Command: command})
	if err == nil {
		t.Fatal("restore committed despite mandatory audit failure")
	}
	current, err = s.GetTask(t.Context(), task.ID)
	if err != nil || current.Status != model.TaskStatusInProgress {
		t.Fatalf("failed restore changed task: %v", err)
	}
	if _, err = s.DB().Exec(`DROP TRIGGER refuse_dispatch_restore_audit`); err != nil {
		t.Fatal(err)
	}
	apply("restore")
	ws, err := s.GetWorkSession(t.Context(), grant.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusActive {
		t.Fatalf("restore cascade closed own bound session: %v", err)
	}
	apply("abandon")
	ws, err = s.GetWorkSession(t.Context(), grant.SessionID)
	if err != nil || ws.Status != model.WorkSessionStatusAbandoned {
		t.Fatalf("abandon failed: %v", err)
	}
	var owners, receipts int
	if err = s.DB().QueryRow(`SELECT count(*) FROM dispatch_lifecycle_handles WHERE owns_task=1`).Scan(&owners); err != nil {
		t.Fatal(err)
	}
	if err = s.DB().QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts`).Scan(&receipts); err != nil || owners != 0 || receipts != 4 {
		t.Fatalf("owner/receipt settlement: owners=%d receipts=%d err=%v", owners, receipts, err)
	}
}
