package app

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestReceiptFirstAcceptanceTerminalWriterOrderings(t *testing.T) {
	for _, order := range []string{"terminal_first", "acceptance_first"} {
		t.Run(order, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			p, s := journalAppProvider(t, root)
			tr := &journalAppTransport{provider: p, store: s}
			cancelTask := func() {
				if err := receiptToolCall(p, t, "tasks", "update", map[string]any{"task_id": "task", "status": "cancelled", "force": true}); err != nil {
					t.Fatalf("ordinary terminal write refused: %v", err)
				}
				receiptCount(t, s.DB(), "SELECT count(*) FROM tasks WHERE id='task' AND status='cancelled'", 1)
			}
			if order == "terminal_first" {
				tr.beforeQueueSend = func() {
					// All host checks and the durable invocation precede this barrier. The
					// real provider's writer must decide eligibility after terminalization.
					cancelTask()
					receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 1)
				}
			} else {
				tr.afterQueueCommit = cancelTask
				tr.fault = "lost_ack"
			}
			tool, _ := journalAppBindings(t, root, tr)
			run, err := receiptRetry(t, tool.ForegroundDispatchService(nil), false)
			if err == nil {
				t.Fatal("selected reply/refusal boundary was not reached")
			}
			if tr.calls != 1 {
				t.Fatal("first dispatch did not make exactly one guarded invocation")
			}
			if order == "terminal_first" {
				if receiptErrorKind(tr.lastEnqueueError) != daemonproto.ErrorKindAdmissionPolicyRefused {
					t.Fatal("terminalization did not produce original authoritative policy refusal")
				}
				receiptCount(t, s.DB(), "SELECT count(*) FROM task_queue", 0)
				receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'", 0)
				receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_session_reservations WHERE state='abandoned'", 1)
				receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='abandoned'", 1)
			} else {
				receiptCount(t, s.DB(), "SELECT count(*) FROM task_queue WHERE run_attempt=0", 1)
				receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_session_reservations WHERE state='transferred'", 1)
				receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 0)
				receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='acceptance'", 1)
				// Historical acceptance replay precedes current task policy,
				// even when called directly rather than reconciled by the host.
				params := tr.guardedParams[0]
				raw, marshalErr := json.Marshal(params)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				replay, replayErr := p.HandleComponentRequest(t.Context(), "daemon", hostproto.MethodEnqueue, raw)
				if replayErr != nil {
					t.Fatal("terminal task policy replaced an exact accepted receipt")
				}
				if _, replayErr = hostproto.DecodeGuardedEnqueueResult(replay, params); replayErr != nil {
					t.Fatal(replayErr)
				}

			}
			var path string
			if err = s.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
				t.Fatal(err)
			}
			if err = p.transport.Close(); err != nil {
				t.Fatal(err)
			}
			fresh := journalAppProviderAt(t, root, path)
			coldTr := &journalAppTransport{provider: fresh, store: s}
			cold, _ := journalAppBindings(t, root, coldTr)
			again, retryErr := receiptRetry(t, cold.ForegroundDispatchService(nil), false)
			if order == "acceptance_first" && (retryErr != nil || again != run) {
				t.Fatal("terminal task policy replaced historical acceptance")
			}
			if order == "terminal_first" && retryErr == nil {
				t.Fatal("terminal rejection became accepted after restart")
			}
			if coldTr.calls != 0 {
				t.Fatal("cold terminal reconciliation resent enqueue")
			}
			receiptCount(t, s.DB(), "SELECT count(*) FROM tasks WHERE id='task' AND status='cancelled'", 1)
			receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 0)
		})
	}
}
