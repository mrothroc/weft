package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"

	"wefthq.dev/weft/core/executor"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Invoke the actual host reporter, adapter, daemon handler, policy transaction
// and production SQLite stores. Human-review facts must survive in the receipt.
func TestAdhocReporterEscalationPreservesStructuredEvent(t *testing.T) {
	for _, diagnostic := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "diagnostic"}[diagnostic], func(t *testing.T) {
			f := newCoordFixture(t)
			f.reserve(t)
			if err := f.adapter.Activate(t.Context()); err != nil {
				t.Fatal(err)
			}
			local := executor.TaskSource(f.host.NewReporter(f.adapter.Grant, nil))
			reporter, err := taskcoord.NewReporter(f.adapter, local)
			if err != nil {
				t.Fatal(err)
			}
			event := executor.EscalationEvent{TaskID: f.task, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Which implementation should proceed?", Options: []string{"retain", "revise"}, GateHistory: []executor.GateAttempt{{AttemptNumber: 1, GateName: "fixture", Disposition: "FAILED", Findings: []string{"human decision"}}}, RevisionCount: 2, RevisionBudget: 4, TaskSpec: json.RawMessage(`{"task":{"title":"fixture"}}`), TargetEngine: "fixture-next", Metadata: map[string]string{"engine": "fixture", "workflow_state": "claimed", "worktree_path": f.root}, Dehydration: &executor.DehydrationPayload{}}
			if diagnostic {
				event.Diagnostic = &executor.FailureDiagnostic{Reason: event.Reason, Message: "scope=observed_process_tree; process evidence requires inspection"}
			}
			ctx := executor.WithLeaseBinding(t.Context(), f.adapter.Grant.Binding())
			if err := reporter.Escalate(ctx, f.adapter.Grant.Run.Lease.Token, event); err != nil {
				t.Fatal(err)
			}
			var raw []byte
			if err := f.store.DB().QueryRowContext(t.Context(), `SELECT receipt FROM adhoc_effect_consumptions WHERE effect_kind='escalate' AND json_extract(scope,'$.task_ref')=?`, f.task).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var receipt map[string]json.RawMessage
			if err := json.Unmarshal(raw, &receipt); err != nil {
				t.Fatal(err)
			}
			if len(receipt["event"]) == 0 {
				t.Fatal("task coordination record lost structured escalation event, including reason and human-review question")
			}
			var got, want any
			if err := json.Unmarshal(receipt["event"], &got); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("recorded escalation=%s want=%s", receipt["event"], encoded)
			}
			row, err := f.store.GetTask(t.Context(), f.task)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != "escalated" {
				t.Fatalf("escalation changed report category: %s", row.Status)
			}
			p, err := weftlocal.New(filepath.Join(f.root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(f.root))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
			listing, err := p.HandleRequest(ctx, "tasks", json.RawMessage(`{"action":"list_escalations"}`))
			if err != nil {
				t.Fatal(err)
			}
			var inbox struct{ Data []struct{ Question string } }
			if err := json.Unmarshal(listing, &inbox); err != nil || len(inbox.Data) != 1 || inbox.Data[0].Question != event.Question {
				t.Fatalf("escalated task pending inbox = %s (%v)", listing, err)
			}
			if f.count(t, "adhoc_task_guards") != 1 {
				t.Fatal("escalation prematurely released exclusive task guard")
			}
		})
	}
}

func TestAdhocLegacyEscalationPayloadAccepted(t *testing.T) {
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := f.adapter.Request("escalate", map[string]string{"message": "legacy reason"})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.adapter.Execute(t.Context(), p)
	if err != nil || receipt.Phase != "closing" || receipt.Event != nil {
		t.Fatalf("legacy escalation changed: %+v %v", receipt, err)
	}
	row, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "escalated" {
		t.Fatalf("legacy status=%s", row.Status)
	}
}

func TestAdhocEscalationRejectsForeignTaskEvent(t *testing.T) {
	f := newCoordFixture(t)
	f.reserve(t)
	if err := f.adapter.Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	p, err := f.adapter.Request("escalate", map[string]any{"message": "review", "event": executor.EscalationEvent{TaskID: "foreign", Reason: "review", Question: "choose"}})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.adapter.Execute(t.Context(), p)
	if err == nil || receipt.Phase != "refused" {
		t.Fatalf("foreign task event accepted: %+v %v", receipt, err)
	}
	row, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "claimed" || f.count(t, "adhoc_task_guards") != 1 {
		t.Fatal("foreign event mutated task or released guard")
	}
}

// Exercise the production ad hoc handler/service/SQLite path with the exact
// session-resume projection the reporter used before and after its correction.
func TestAdhocSessionResumeEscalationMessageContract(t *testing.T) {
	for _, old := range []bool{true, false} {
		t.Run(map[bool]string{true: "old_explanation_message_refused", false: "reason_message_accepted"}[old], func(t *testing.T) {
			f := newCoordFixture(t)
			f.reserve(t)
			if err := f.adapter.Activate(t.Context()); err != nil {
				t.Fatal(err)
			}
			const reason = "SESSION_RESUME_UNAVAILABLE"
			const explanation = "SESSION_RESUME_UNAVAILABLE: adapter=codex started=false: retained session unavailable sentinel"
			event := executor.EscalationEvent{TaskID: f.task, Reason: reason, Question: explanation, Diagnostic: &executor.FailureDiagnostic{Reason: reason, Message: explanation}, Metadata: map[string]string{"workflow_state": "working", "worktree_path": f.root}}
			message := reason
			if old {
				message = explanation
			}
			request, err := f.adapter.Request("escalate", daemonproto.TaskAdhocCommand{Message: message, Event: &event})
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := f.adapter.Execute(executor.WithLeaseBinding(t.Context(), f.adapter.Grant.Binding()), request)
			row, readErr := f.store.GetTask(t.Context(), f.task)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if old {
				t.Logf("real provider old-shape refusal: phase=%s refusal=%q error=%v", receipt.Phase, receipt.Refusal, err)
				if err == nil || !strings.Contains(err.Error(), "invalid") || receipt.Version != 2 || receipt.Phase != "refused" || receipt.Refusal != "invalid" || receipt.Event != nil || row.Status != "claimed" {
					t.Fatalf("old payload not refused honestly: receipt=%+v task=%s err=%v", receipt, row.Status, err)
				}
			} else {
				if err != nil || receipt.Phase != "closing" || row.Status != "escalated" || receipt.Event == nil || receipt.Event.Reason != reason || receipt.Event.Question != explanation || receipt.Event.Diagnostic == nil || *receipt.Event.Diagnostic != *event.Diagnostic {
					t.Fatalf("corrected payload lost event/ack: receipt=%+v task=%s err=%v", receipt, row.Status, err)
				}
				t.Logf("real provider new-shape acceptance: phase=%s diagnostic=%q", receipt.Phase, receipt.Event.Diagnostic.Message)
			}
			var raw []byte
			if err := f.store.DB().QueryRowContext(t.Context(), `SELECT receipt FROM adhoc_effect_consumptions WHERE operation_id=?`, request.Operation.OperationID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var persisted daemonproto.AdhocEffectReceipt
			if err := json.Unmarshal(raw, &persisted); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(persisted, receipt) {
				t.Fatalf("returned receipt differs from durable outcome: persisted=%+v returned=%+v", persisted, receipt)
			}
			if f.count(t, "adhoc_task_guards") != 1 {
				t.Fatal("terminal payload validation released task guard")
			}
		})
	}
}

func TestAdhocEscalationAtomicityAndReplay(t *testing.T) {
	for _, fail := range []bool{true, false} {
		name := "replay"
		if fail {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			f := newCoordFixture(t)
			ctx := t.Context()
			f.enqueue(t)
			f.reserve(t)
			if err := f.adapter.Activate(ctx); err != nil {
				t.Fatal(err)
			}
			before, err := f.store.GetTask(ctx, f.task)
			if err != nil {
				t.Fatal(err)
			}
			if fail {
				_, err := f.store.DB().ExecContext(ctx, `CREATE TRIGGER fixture_pause_failure BEFORE INSERT ON pending_escalations
                    WHEN (SELECT status FROM tasks WHERE id=NEW.task_id)='escalated'
                    BEGIN SELECT RAISE(ABORT, 'fixture fault after task park'); END`)
				if err != nil {
					t.Fatal(err)
				}
			}
			event := executor.EscalationEvent{TaskID: f.task, Reason: "fixture", Question: "Proceed?"}
			request, err := f.adapter.Request("escalate", daemonproto.TaskAdhocCommand{Message: event.Reason, Event: &event})
			if err != nil {
				t.Fatal(err)
			}
			issued := f.issue(t, request)
			raw, err := json.Marshal(issued)
			if err != nil {
				t.Fatal(err)
			}
			apply := func() daemonproto.AdhocEffectResult {
				t.Helper()
				response, err := f.adapter.Call(ctx, daemonproto.MethodTaskAdhocApply, raw)
				if err != nil {
					t.Fatal(err)
				}
				result, err := daemonproto.DecodeAdhocEffectResult(response, issued)
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			first := apply()
			after, err := f.store.GetTask(ctx, f.task)
			if err != nil {
				t.Fatal(err)
			}
			var status string
			if err := f.store.DB().QueryRowContext(ctx, "SELECT status FROM task_queue WHERE task_id=?", f.task).Scan(&status); err != nil || status != "pending" {
				t.Fatalf("pool row status = %q, err = %v", status, err)
			}
			if fail {
				if first.Receipt.Phase != "refused" || after.Status != before.Status || after.ClaimedBy != before.ClaimedBy ||
					!after.UpdatedAt.Equal(before.UpdatedAt) || f.count(t, "pending_escalations") != 0 {
					t.Fatalf("partial pause: receipt=%+v task=%+v", first.Receipt, after)
				}
				return
			}
			if first.Receipt.Phase != "closing" || after.Status != "escalated" {
				t.Fatalf("pause failed: receipt=%+v task=%+v", first.Receipt, after)
			}
			dbPath := filepath.Join(f.root, ".weft", "sdlc.db")
			assertInboxWriterContention(t, f.root, dbPath, f.store, f.task)
			read := func() []*daemonesc.Escalation {
				t.Helper()
				p, err := weftlocal.New(dbPath, weftlocal.WithProjectRoot(f.root))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := p.Close(); err != nil {
						t.Error(err)
					}
				})
				registry := NewRegistry()
				RegisterPluginHandlers(registry, p)
				params, err := json.Marshal(daemonproto.LocalPendingEscalationsParams{TaskID: f.task})
				if err != nil {
					t.Fatal(err)
				}
				result, err := registry.HandleRequest(ctx, "inbox-recovery", "daemon", daemonproto.MethodLocalPendingEscalations, params)
				if err != nil {
					t.Fatal(err)
				}
				var rows []*daemonesc.Escalation
				if err := json.Unmarshal(result, &rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			original := read()
			replay := apply()
			listed := read()
			if !replay.Historical || !reflect.DeepEqual(first.Receipt, replay.Receipt) ||
				len(original) != 1 || len(listed) != 1 || original[0].ID != listed[0].ID || f.count(t, "pending_escalations") != 1 {
				t.Fatalf("replay changed pending decisions: first=%+v replay=%+v original=%+v listed=%+v", first, replay, original, listed)
			}
		})
	}
}

func assertInboxWriterContention(t *testing.T, root, path string, warm storage.Store, task string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	writer, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback() })
	if _, err := writer.ExecContext(t.Context(), "UPDATE tasks SET id=id WHERE 0"); err != nil {
		t.Fatal(err)
	}
	for _, options := range [][]weftlocal.Option{nil, {weftlocal.WithStore(warm)}} {
		p, err := weftlocal.New(path, append(options, weftlocal.WithProjectRoot(root))...)
		if err != nil {
			t.Fatal(err)
		}
		// A warm injected store is owned by the outer fixture.
		if len(options) == 0 {
			t.Cleanup(func() {
				if err := p.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		start := time.Now()
		_, err = p.PendingEscalations(ctx, task)
		cancel()
		if err == nil || time.Since(start) > time.Second {
			t.Fatalf("contended inbox read took %v, err=%v", time.Since(start), err)
		}
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	var outstanding int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM pending_escalations WHERE consumed_at IS NULL").Scan(&outstanding); err != nil || outstanding != 1 {
		t.Fatalf("outstanding intents=%d, err=%v", outstanding, err)
	}
}
