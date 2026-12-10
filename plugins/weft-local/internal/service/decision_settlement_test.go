package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func acceptedNativeDecision(t *testing.T) (*contextLifecycleFixture, daemonproto.DispatchSettlementApplyParams) {
	t.Helper()
	f := nativeContextFixture(t)
	port, ok := any(f.native).(interface {
		SettlementBackend() daemonproto.DispatchSettlementBackend
	})
	if !ok {
		t.Fatal("native settlement backend is unavailable")
	}
	f.open(t)
	if _, err := f.apply(t, "reopen"); err != nil {
		t.Fatal(err)
	}
	accepted, err := f.native.SubmitDispatch(t.Context(), f.enqueue(t))
	if err != nil {
		t.Fatal(err)
	}
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: "question-original", Answer: "retry", Actor: "fixture-operator", AcceptanceEffectID: accepted.LifecycleReceipt.EffectID, AcceptanceCommandDigest: accepted.LifecycleReceipt.CommandDigest}
	digest, err := daemonproto.DispatchSettlementCommandDigest(f.binding.Binding, command)
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.DispatchSettlementApplyParams{Version: 1, Binding: f.binding.Binding, Handle: f.handle, ExpectedProviderNamespace: f.binding.ExpectedProviderNamespace, EffectID: "native-resolution", Command: command, CommandDigest: digest}
	_ = port
	return f, p
}

func TestNativeDecisionSettlement(t *testing.T) {
	f, p := acceptedNativeDecision(t)
	backend := f.native.SettlementBackend()
	first, err := backend.Apply(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := backend.Apply(t.Context(), p)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatal("receipt replay changed", err)
	}
	if err = f.store.WithTx(t.Context(), func(tx storage.Store) error {
		record, e := tx.(storage.DecisionRepository).ReadTaskDecision(t.Context(), "native-decision")
		if e != nil {
			return e
		}
		if record.Decision.Answer != "retry" || record.Decision.ResolvedBy != "fixture-operator" || record.Decision.ConsumptionState != "settled" || record.Decision.Revision == "question-original" {
			t.Fatal("resolution not committed", record)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchSettlementApplyResult(raw); err != nil {
		t.Fatal(err)
	}
	var logs, permits int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM work_logs WHERE agent_name='fixture-operator'`).Scan(&logs); err != nil || logs != 1 {
		t.Fatal("required settlement audit missing", logs, err)
	}
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM decision_consumption_claims WHERE state='settled' AND write_permit=0`).Scan(&permits); err != nil || permits != 1 {
		t.Fatal("consumption not committed", err)
	}
}

func TestNativeDecisionSettlementRollback(t *testing.T) {
	for _, stage := range []string{"resolution", "audit", "receipt", "consumption"} {
		t.Run(stage, func(t *testing.T) {
			f, p := acceptedNativeDecision(t)
			sql := map[string]string{
				"resolution":  `CREATE TRIGGER settlement_fault BEFORE UPDATE ON task_decisions BEGIN SELECT RAISE(ABORT,'injected settlement fault');END`,
				"audit":       `CREATE TRIGGER settlement_fault BEFORE INSERT ON work_logs BEGIN SELECT RAISE(ABORT,'injected settlement fault');END`,
				"receipt":     `CREATE TRIGGER settlement_fault BEFORE INSERT ON decision_settlement_receipts BEGIN SELECT RAISE(ABORT,'injected settlement fault');END`,
				"consumption": `CREATE TRIGGER settlement_fault BEFORE UPDATE ON decision_consumption_claims WHEN NEW.state='settled' BEGIN SELECT RAISE(ABORT,'injected settlement fault');END`,
			}[stage]
			if _, err := f.store.DB().Exec(sql); err != nil {
				t.Fatal(err)
			}
			if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err == nil {
				t.Fatal("fault produced a successful settlement")
			}
			for _, q := range []string{`SELECT count(*) FROM decision_settlement_receipts`, `SELECT count(*) FROM work_logs WHERE agent_name='fixture-operator'`, `SELECT count(*) FROM decision_consumption_claims WHERE state<>'accepted' OR write_permit<>0`, `SELECT count(*) FROM task_decision_revisions WHERE revision<>'question-original'`, `SELECT count(*) FROM task_decisions WHERE resolved_at IS NOT NULL OR revision<>'question-original'`} {
				var n int
				if err := f.store.DB().QueryRow(q).Scan(&n); err != nil || n != 0 {
					t.Fatal("partial settlement survived rollback", q, n, err)
				}
			}
			if _, err := f.store.DB().Exec(`DROP TRIGGER settlement_fault`); err != nil {
				t.Fatal(err)
			}
			if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err != nil {
				t.Fatal("rollback prevented exact retry", err)
			}
		})
	}
}

func TestNativeDecisionSettlementAuthorityBeforeReplay(t *testing.T) {
	for _, replay := range []bool{false, true} {
		for _, kind := range []string{"acceptance_effect", "acceptance_digest", "missing_acceptance", "lost_claim", "namespace", "root", "epoch"} {
			t.Run(fmt.Sprintf("%t/%s", replay, kind), func(t *testing.T) {
				f, p := acceptedNativeDecision(t)
				backend := f.native.SettlementBackend()
				if replay {
					if _, err := backend.Apply(t.Context(), p); err != nil {
						t.Fatal(err)
					}
				}
				read := daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: p.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace}
				switch kind {
				case "acceptance_effect":
					p.Command.AcceptanceEffectID = "foreign-effect"
				case "acceptance_digest":
					p.Command.AcceptanceCommandDigest = strings.Repeat("b", 64)
				case "missing_acceptance":
					if _, err := f.store.DB().Exec(`DELETE FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`); err != nil {
						t.Fatal(err)
					}
				case "lost_claim":
					if _, err := f.store.DB().Exec(`UPDATE decision_consumption_claims SET state='released'`); err != nil {
						t.Fatal(err)
					}
				case "namespace":
					p.ExpectedProviderNamespace = "foreign"
					read.ExpectedProviderNamespace = "foreign"
				case "root":
					p.Binding.RepoRoot = "foreign-root"
					read.Binding = p.Binding
				case "epoch":
					p.Handle.Token = "foreign-token"
					read.Handle = p.Handle
				}
				var err error
				p.CommandDigest, err = daemonproto.DispatchSettlementCommandDigest(p.Binding, p.Command)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = backend.Apply(t.Context(), p); err == nil {
					t.Fatal("unauthorized apply/replay succeeded")
				}
				if kind != "acceptance_effect" && kind != "acceptance_digest" {
					if _, err = backend.Read(t.Context(), read); err == nil {
						t.Fatal("historical receipt became live authority")
					}
				}
				var n int
				if err = f.store.DB().QueryRow(`SELECT count(*) FROM decision_settlement_receipts`).Scan(&n); err != nil || n != map[bool]int{true: 1, false: 0}[replay] {
					t.Fatal("refusal changed receipts", err)
				}
			})
		}
	}
}

func TestNativeDecisionSettlementRetainedAfterDeletion(t *testing.T) {
	f, p := acceptedNativeDecision(t)
	first, err := f.native.SettlementBackend().Apply(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	var bytesBefore []byte
	if err = f.store.DB().QueryRow(`SELECT receipt FROM decision_settlement_receipts`).Scan(&bytesBefore); err != nil {
		t.Fatal(err)
	}
	leaser := pluginsqlite.NewSQLiteTaskLeaser(f.store.DB(), "retention-worker", []string{"engine"})
	lease, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = leaser.UpdateStatus(t.Context(), lease.LeaseToken, "completed"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.EndWorkSession(t.Context(), p.Binding.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusEnded}); err != nil {
		t.Fatal(err)
	}
	if err = f.svc.Delete(t.Context(), p.Binding.TaskID); err != nil {
		t.Fatal(err)
	}
	// Model retention-independent cleanup, with no authority table rewrite.
	for _, sql := range []string{`DELETE FROM task_queue`, `DELETE FROM task_decisions`, `VACUUM`} {
		if _, err = f.store.DB().Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storeinit.OpenSQLite(filepath.Join(f.context.RepoRoot, "test.db"), f.context.RepoRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	s := reopened.(*pluginsqlite.SQLiteStore)
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	native := s.DecisionContextStore()
	tasks := NewTaskService(DepsFromFullStore(s))
	next := f.binding
	next.Generation = "2"
	next.ClaimID = "recovery-claim"
	opened, err := tasks.NewDispatchLifecycleBackend(native).Open(t.Context(), next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = native.SettlementBackend().Apply(t.Context(), p); err == nil {
		t.Fatal("old epoch replay succeeded after deletion")
	}
	p.Handle = opened.Handle
	replay, err := native.SettlementBackend().Apply(t.Context(), p)
	if err != nil || !reflect.DeepEqual(first.Receipt, replay.Receipt) {
		t.Fatal("retained receipt changed", err)
	}
	read, err := native.SettlementBackend().Read(t.Context(), daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: p.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace})
	if err != nil || len(read.Receipts) != 1 || !reflect.DeepEqual(first.Receipt, read.Receipts[0]) {
		t.Fatal("retained read failed", err)
	}
	var bytesAfter []byte
	if err = s.DB().QueryRow(`SELECT receipt FROM decision_settlement_receipts`).Scan(&bytesAfter); err != nil || !bytes.Equal(bytesBefore, bytesAfter) {
		t.Fatal("original command/receipt bytes changed", err)
	}
	var audit, claim int
	if err = s.DB().QueryRow(`SELECT count(*) FROM work_logs WHERE agent_name='fixture-operator'`).Scan(&audit); err != nil || audit != 1 {
		t.Fatal("audit lost after deletion", err)
	}
	if err = s.DB().QueryRow(`SELECT count(*) FROM decision_consumption_claims WHERE state='settled' AND write_permit=0`).Scan(&claim); err != nil || claim != 1 {
		t.Fatal("consumption lost after deletion", err)
	}
}

func TestNativeDecisionSettlementMissingRetainedReceiptRefused(t *testing.T) {
	f, p := acceptedNativeDecision(t)
	if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`DELETE FROM decision_settlement_receipts`); err != nil {
		t.Fatal(err)
	}
	read := daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: p.Binding, Handle: p.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace}
	if _, err := f.native.SettlementBackend().Read(t.Context(), read); err == nil {
		t.Fatal("lost receipt exposed a false unsettled outcome")
	}
	if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err == nil {
		t.Fatal("lost receipt authorized another effect")
	}
}

func TestNativeDecisionSettlementUnresolvedQueuePruning(t *testing.T) {
	f, p := acceptedNativeDecision(t)
	var acceptanceBefore []byte
	if err := f.store.DB().QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`).Scan(&acceptanceBefore); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(t.Context(), p.Binding.TaskID); err == nil {
		t.Fatal("unsettled exclusive claim allowed task deletion")
	}
	if _, err := f.store.DB().Exec(`DELETE FROM task_queue`); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storeinit.OpenSQLite(filepath.Join(f.context.RepoRoot, "test.db"), f.context.RepoRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	s := reopened.(*pluginsqlite.SQLiteStore)
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	native := s.DecisionContextStore()
	next := f.binding
	next.Generation = "2"
	next.ClaimID = "pruned-recovery"
	opened, err := NewTaskService(DepsFromFullStore(s)).NewDispatchLifecycleBackend(native).Open(t.Context(), next)
	if err != nil {
		t.Fatal(err)
	}
	p.Handle = opened.Handle
	first, err := native.SettlementBackend().Apply(t.Context(), p)
	if err != nil {
		t.Fatal("unresolved consumption lost after queue pruning", err)
	}
	replay, err := native.SettlementBackend().Apply(t.Context(), p)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal("resolution replay changed", err)
	}
	var acceptanceAfter []byte
	if err = s.DB().QueryRow(`SELECT receipt FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'`).Scan(&acceptanceAfter); err != nil || !bytes.Equal(acceptanceBefore, acceptanceAfter) {
		t.Fatal("acceptance rewritten after pruning", err)
	}
}

func TestNativeDecisionSettlementEffectCannotBeReusedByLifecycle(t *testing.T) {
	f, p := acceptedNativeDecision(t)
	if _, err := f.native.SettlementBackend().Apply(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	leaser := pluginsqlite.NewSQLiteTaskLeaser(f.store.DB(), "effect-worker", []string{"engine"})
	lease, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = leaser.UpdateStatus(t.Context(), lease.LeaseToken, "completed"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.EndWorkSession(t.Context(), p.Binding.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusEnded}); err != nil {
		t.Fatal(err)
	}
	reserve := f.reserve
	reserve.PreparationID = "next-preparation"
	reserve.Begin.ExecutionSource = "enqueue"
	reserve.Begin.Metadata = map[string]string{}
	grant, err := f.backend.Reserve(t.Context(), reserve)
	if err != nil {
		t.Fatal(err)
	}
	b := p.Binding
	b.AdmissionKey = "next-operation"
	b.ProviderAdmissionKey = "next-provider-key"
	b.RunID = "next-run"
	b.EscalationID = ""
	b.SessionID = grant.SessionID
	b.PreparationID = grant.PreparationID
	opened, err := f.backend.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: "1", ClaimID: "next-claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: p.ExpectedProviderNamespace})
	if err != nil {
		t.Fatal(err)
	}
	command := daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(b, command)
	if err != nil {
		t.Fatal(err)
	}
	effect := daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: b, Handle: opened.Handle, ExpectedProviderNamespace: p.ExpectedProviderNamespace, EffectID: p.EffectID, Command: command, CommandDigest: digest}
	if _, err = f.backend.Apply(t.Context(), effect); err == nil {
		t.Fatal("lifecycle reused retained settlement effect identity")
	}
	effect.EffectID = "fresh-rejection"
	if _, err = f.backend.Apply(t.Context(), effect); err != nil {
		t.Fatal("fresh lifecycle effect refused", err)
	}
}
