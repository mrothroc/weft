package app

import (
	"database/sql"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// TestReceiptServiceColdRestartMatrix places a failure in the host acknowledgement
// transaction, after the real stdio provider has committed its own transaction.
// The old Service is discarded and the provider process is closed and restarted.
func TestReceiptServiceColdRestartMatrix(t *testing.T) {
	for _, kind := range []string{"reopen", "restore", "abandon", "acceptance", "resolve", "seal_rejected"} {
		t.Run(kind, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			red := kind != "abandon"
			if red {
				characterizationSeedEscalation(t, root, "task")
			}
			provider, store := journalAppProvider(t, root)
			if red {
				receiptExec(t, store.DB(), "UPDATE tasks SET status='escalated' WHERE id='task'")
			}
			tr := &journalAppTransport{provider: provider, store: store, malformedQueueInventory: kind == "restore" || kind == "abandon" || kind == "seal_rejected"}
			tool, _ := journalAppBindings(t, root, tr)
			service := tool.ForegroundDispatchService(nil)
			var submit func() error
			var finalize func()
			if red {
				p, err := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				submit = func() error { _, err := p.Submit(t.Context()); return err }
				finalize = func() { p.FinalizeSession(t.Context()) }
			} else {
				p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				submit = func() error { _, err := p.Submit(t.Context()); return err }
				finalize = func() { p.FinalizeSession(t.Context()) }
			}
			host, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = host.Close() }()
			if kind == "resolve" {
				receiptExec(t, host, `CREATE TRIGGER lose_host_ack BEFORE UPDATE ON dispatch_enqueue_submissions WHEN json_extract(NEW.state,'$.Effects.resolve.State')='ack' BEGIN SELECT RAISE(ABORT,'injected host ack failure'); END`)
			} else {
				// The kind comes from the fixed test roster, never external input.
				receiptExec(t, host, `CREATE TRIGGER lose_host_ack BEFORE INSERT ON dispatch_provider_evidence WHEN NEW.kind='`+kind+`' BEGIN SELECT RAISE(ABORT,'injected host ack failure'); END`)
			}
			if err = submit(); err == nil {
				t.Fatal("host acknowledgement fault was not reached")
			}
			t.Logf("injected boundary disposition: %v; queue classifier: %s", err, journalRule(tr.lastEnqueueError))
			// Finalization is also unable to acknowledge the selected durable fact.
			finalize()
			var oldRun string
			if err = host.QueryRow("SELECT run_id FROM dispatch_enqueue_submissions ORDER BY rowid LIMIT 1").Scan(&oldRun); err != nil {
				t.Fatal(err)
			}
			if kind == "resolve" {
				receiptCount(t, host, "SELECT count(*) FROM "+escalation.HistoryTableName+" WHERE resolved_at IS NOT NULL", 0)
				receiptCount(t, host, "SELECT count(*) FROM dispatch_enqueue_submissions WHERE json_extract(state,'$.Effects.resolve.State')='ack'", 0)
			} else {
				receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind=?", 1, kind)
				receiptCount(t, host, "SELECT count(*) FROM dispatch_provider_evidence WHERE kind=?", 0, kind)
			}
			before := receiptProviderSnapshot(t, store.DB(), oldRun)
			if red {
				receiptCount(t, store.DB(), "SELECT count(*) FROM task_status_log WHERE from_status='escalated' AND to_status='in_progress'", 1)
			}
			if kind == "restore" {
				receiptCount(t, store.DB(), "SELECT count(*) FROM task_status_log WHERE from_status='in_progress' AND to_status='escalated'", 1)
			}
			if kind == "restore" && (before.task != "escalated" || before.reservation != "bound" || before.session != "active") {
				t.Fatalf("restore co-commit incomplete: %+v", before)
			}
			if kind == "abandon" && (before.reservation != "abandoned" || before.session != "abandoned") {
				t.Fatalf("abandon co-commit incomplete: %+v", before)
			}
			if kind == "acceptance" || kind == "resolve" {
				receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", 1)
			}
			var providerPath string
			if err = store.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&providerPath); err != nil {
				t.Fatal(err)
			}
			if err = provider.transport.Close(); err != nil {
				t.Fatal(err)
			}
			receiptExec(t, host, "DROP TRIGGER lose_host_ack")
			fresh := journalAppProviderAt(t, root, providerPath)
			coldTr := &journalAppTransport{provider: fresh, store: store}
			cold, _ := journalAppBindings(t, root, coldTr)
			run, retryErr := receiptRetry(t, cold.ForegroundDispatchService(nil), red)
			if kind == "abandon" {
				if retryErr == nil {
					t.Fatal("rejected enqueue became accepted")
				}
				if coldTr.calls != 0 {
					t.Fatal("terminal rejected occurrence was resubmitted")
				}
			} else if retryErr != nil {
				t.Log(coldTr.methods)
				t.Fatalf("cold receipt reconciliation required operator action: %v; lifecycle=%s queue=%s", retryErr, journalRule(coldTr.lastLifecycleError), journalRule(coldTr.lastEnqueueError))
			}
			if kind == "acceptance" || kind == "resolve" {
				if coldTr.calls != 0 || run != oldRun {
					t.Fatal("historical acceptance was resubmitted or rotated")
				}
				journalAssertAcceptedEvidence(t, root, oldRun)
			}
			if kind != "resolve" {
				receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind=? AND run_id=?", 1, kind, oldRun)
				receiptCount(t, host, "SELECT count(*) FROM dispatch_provider_evidence WHERE kind=? AND run_id=?", 1, kind, oldRun)
			}
			if kind == "restore" || kind == "abandon" || kind == "seal_rejected" {
				after := receiptProviderSnapshot(t, store.DB(), oldRun)
				if after.reservation != "abandoned" || after.session != "abandoned" {
					t.Fatalf("recovery did not retire exact owner: %+v", after)
				}
				receiptCount(t, store.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='abandon' AND run_id=?", 1, oldRun)
			}
			if red {
				receiptCount(t, host, "SELECT count(*) FROM "+escalation.HistoryTableName+" WHERE resolved_at IS NOT NULL", 1)
				if (kind == "restore" || kind == "seal_rejected") && run == oldRun {
					t.Fatal("compensated redispatch failed to reserve a fresh successor")
				}
			}
			wantQueue := 1
			if kind == "abandon" {
				wantQueue = 0
			}
			receiptCount(t, store.DB(), "SELECT count(*) FROM task_queue", wantQueue)
			if red {
				wantReopen := 1
				if kind == "restore" || kind == "seal_rejected" {
					wantReopen = 2
				}
				receiptCount(t, store.DB(), "SELECT count(*) FROM task_status_log WHERE from_status='escalated' AND to_status='in_progress'", wantReopen)
			}
			if kind == "restore" {
				receiptCount(t, store.DB(), "SELECT count(*) FROM task_status_log WHERE from_status='in_progress' AND to_status='escalated'", 1)
			}
			var resolution string
			if red {
				if err = host.QueryRow("SELECT resolved_at || answer || resolved_by FROM " + escalation.HistoryTableName + "").Scan(&resolution); err != nil {
					t.Fatal(err)
				}
			}
			// Accepted replay must remain read-only after both lifetimes were rebuilt.
			calls := coldTr.calls
			_, _ = receiptRetry(t, cold.ForegroundDispatchService(nil), red)
			if coldTr.calls != calls {
				t.Fatal("settled replay repeated a provider effect")
			}
			if red {
				var replayResolution string
				if err = host.QueryRow("SELECT resolved_at || answer || resolved_by FROM " + escalation.HistoryTableName + "").Scan(&replayResolution); err != nil || replayResolution != resolution {
					t.Fatal("accepted replay repeated or changed escalation resolution")
				}
			}
		})
	}
}

type receiptDomainSnapshot struct{ task, reservation, session string }

func receiptProviderSnapshot(t *testing.T, db *sql.DB, run string) receiptDomainSnapshot {
	t.Helper()
	var s receiptDomainSnapshot
	if err := db.QueryRow(`SELECT t.status,r.state,w.status FROM dispatch_session_reservations r JOIN work_sessions w ON w.id=r.session_id JOIN tasks t ON t.id=r.task_id WHERE r.run_id=?`, run).Scan(&s.task, &s.reservation, &s.session); err != nil {
		t.Fatal(err)
	}
	return s
}
func receiptExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
func receiptCount(t *testing.T, db *sql.DB, query string, want int, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("durable cardinality=%d, want %d (%s)", got, want, query)
	}
}

func receiptRetry(t *testing.T, service *dispatch.Service, red bool) (string, error) {
	t.Helper()
	if red {
		p, err := service.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: "task", Model: "model", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
		if err != nil {
			return "", err
		}
		defer p.FinalizeSession(t.Context())
		out, err := p.Submit(t.Context())
		return out.RunID, err
	}
	p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "journal-key"}, dispatch.ConfigSnapshot{})
	if err != nil {
		return "", err
	}
	defer p.FinalizeSession(t.Context())
	out, err := p.Submit(t.Context())
	return out.RunID, err
}
