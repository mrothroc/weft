package daemoncontract_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
)

func publicQueuePage(t *testing.T, h *servertest.WorkerHarness, id string) map[string]any {
	t.Helper()
	args := map[string]any{"action": "list_queue", "all_projects": true, "task_id": id}
	direct := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_queue", args))
	proxy := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tools", "handle", map[string]any{"tool": "tasks", "arguments": args}))
	if !bytes.Equal(direct, proxy) {
		t.Fatalf("read routes differ: %s / %s", direct, proxy)
	}
	var page map[string]any
	if err := json.Unmarshal(direct, &page); err != nil {
		t.Fatal(err)
	}
	return page
}

func queuePageRow(t *testing.T, page map[string]any) map[string]any {
	t.Helper()
	items, ok := page["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("expected one row: %+v", page)
	}
	return items[0].(map[string]any)
}

func assertQueueGolden(t *testing.T, page map[string]any, key string) {
	t.Helper()
	raw, err := os.ReadFile("../testdata/task_queue_read.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	row := queuePageRow(t, page)
	for _, key := range []string{"queue_id", "task_id"} {
		if row[key] == "" {
			t.Fatalf("empty %s", key)
		}
		row[key] = "<id>"
	}
	for _, key := range []string{"enqueued_at", "leased_at", "lease_expires_at", "terminal_at"} {
		if row[key] != nil {
			stamp, err := time.Parse(time.RFC3339Nano, row[key].(string))
			if err != nil || stamp.Location() != time.UTC {
				t.Fatalf("invalid UTC %s: %v", key, row[key])
			}
			row[key] = "<time>"
		}
	}
	page["applied_filters"].(map[string]any)["task_id"] = "<id>"
	if !reflect.DeepEqual(page, fixture[key]) {
		t.Fatalf("%s contract: got %#v want %#v", key, page, fixture[key])
	}
}

// Uses the real SQLite leaser and framed worker handlers, never a fake store.
func TestQueueReadWorkerLifecycle(t *testing.T) {
	for _, outcome := range []string{"completed", "failed", "escalated"} {
		t.Run(outcome, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			id := h.SeedTask(json.RawMessage(`{"prompt":"inspect me"}`), executor.TaskContract{}, "codex", nil)
			before := publicQueuePage(t, h, id)
			queueID := queuePageRow(t, before)["queue_id"]
			enqueued := queuePageRow(t, before)["enqueued_at"]
			assertQueueGolden(t, before, "queued")
			servertest.MustResultBytes(t, h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"codex"}, MaxParallel: 1}}))
			var lease hostPluginWorkerLease
			if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
				t.Fatal(err)
			}
			servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
			leased := publicQueuePage(t, h, id)
			row := queuePageRow(t, leased)
			if row["queue_id"] != queueID || row["enqueued_at"] != enqueued {
				t.Fatal("dispatch identity changed")
			}
			start, e1 := time.Parse(time.RFC3339Nano, row["leased_at"].(string))
			end, e2 := time.Parse(time.RFC3339Nano, row["lease_expires_at"].(string))
			if e1 != nil || e2 != nil || !end.After(start) {
				t.Fatal("invalid lease timestamps")
			}
			assertQueueGolden(t, leased, "leased")
			switch outcome {
			case "completed":
				servertest.MustResultBytes(t, h.Call("worker_progress", hostProgressParams{LeaseToken: lease.LeaseToken, Percentage: 50, Message: "working"}))
				enterHarnessCheckedWork(t, h, lease.LeaseToken)
				servertest.MustResultBytes(t, h.Call("worker_complete", hostCompleteParams{LeaseToken: lease.LeaseToken, Result: executor.RunResult{Success: true}}))
			case "failed":
				servertest.MustResultBytes(t, h.Call("worker_fail", hostFailParams{LeaseToken: lease.LeaseToken, Reason: "test failure"}))
			case "escalated":
				servertest.MustResultBytes(t, h.Call("worker_escalate", hostEscalateParams{LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{Reason: executor.EscalationReasonHumanReviewRequest, Question: "inspect", Options: []string{"retry"}}}))
			}
			terminal := publicQueuePage(t, h, id)
			row = queuePageRow(t, terminal)
			if row["queue_id"] != queueID || row["enqueued_at"] != enqueued {
				t.Fatal("terminal lost dispatch identity")
			}
			kind := "failed"
			if outcome == "completed" {
				kind = "completed"
			}
			// A terminal dispatch reports when it ended and which worker held its
			// last lease; the ended lease itself is cleared.
			if row["terminal_at"] == nil || row["lease_holder"] != servertest.WorkerID || row["leased_at"] == nil {
				t.Fatalf("terminal row lost dispatch timing/holder: %v", row)
			}
			if row["lease_expires_at"] != nil {
				t.Fatalf("terminal row kept its lease expiry: %v", row)
			}
			if _, err := time.Parse(time.RFC3339Nano, row["terminal_at"].(string)); err != nil {
				t.Fatalf("invalid terminal_at: %v", row["terminal_at"])
			}
			assertQueueGolden(t, terminal, kind)
		})
	}
}

// An old inconsistent row is observed as stored, even when lease acquisition
// would reap it. Read twice, and verify every queue column remains unchanged.
func TestQueueReadLegacyAndExpiredNoReap(t *testing.T) {
	for _, status := range []string{"pending", "leased"} {
		t.Run(status, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			id := h.SeedTask(json.RawMessage(`{"prompt":"historical"}`), executor.TaskContract{}, "codex", nil)
			if _, err := h.Store.DB().Exec(`UPDATE tasks SET status='escalated' WHERE id=?`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := h.Store.DB().Exec(`UPDATE task_queue SET status=?, leased_by='old-worker', leased_at='2020-01-01 00:00:00', lease_expires_at='2020-01-01 00:05:00' WHERE task_id=?`, status, id); err != nil {
				t.Fatal(err)
			}
			snapshot := func() []any {
				rows, err := h.Store.DB().Query(`SELECT * FROM task_queue WHERE task_id=?`, id)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rows.Close() }()
				cols, err := rows.Columns()
				if err != nil {
					t.Fatal(err)
				}
				values := make([]any, len(cols))
				ptrs := make([]any, len(cols))
				for i := range values {
					ptrs[i] = &values[i]
				}
				if !rows.Next() {
					t.Fatal("missing fixture")
				}
				if err := rows.Scan(ptrs...); err != nil {
					t.Fatal(err)
				}
				return values
			}
			before := snapshot()
			first := publicQueuePage(t, h, id)
			second := publicQueuePage(t, h, id)
			row := queuePageRow(t, first)
			want := "queued"
			if status == "leased" {
				want = "leased"
			}
			if row["state"] != want || row["lease_holder"] != "old-worker" || row["terminal_kind"] != nil {
				t.Fatalf("rewrote stored facts: %v", row)
			}
			if !reflect.DeepEqual(first, second) || !reflect.DeepEqual(before, snapshot()) {
				t.Fatal("read mutated queue")
			}
		})
	}
}

func TestQueueReadRefusalGolden(t *testing.T) {
	t.Setenv("WEFT_WORKSPACE", "")
	h := servertest.NewWorkerHarness(t)
	raw, err := os.ReadFile("../testdata/task_queue_read.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Refusals []struct {
			Params  map[string]any `json:"params"`
			Code    string         `json:"code"`
			Message string         `json:"message"`
		} `json:"refusals"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Refusals) != 4 {
		t.Fatalf("missing refusal cases: %d", len(fixture.Refusals))
	}
	for _, tc := range fixture.Refusals {
		t.Run(tc.Message, func(t *testing.T) {
			direct := doRequest(t, h.Writer, h.Reader, "tasks", "list_queue", tc.Params)
			proxy := doRequest(t, h.Writer, h.Reader, "tools", "handle", map[string]any{"tool": "tasks", "arguments": tc.Params})
			if direct.Error == nil || direct.Error.Code != tc.Code || direct.Error.Message != tc.Message {
				t.Fatalf("refusal: got %+v, want %s: %s", direct.Error, tc.Code, tc.Message)
			}
			if !reflect.DeepEqual(direct.Error, proxy.Error) {
				t.Fatalf("refusal routes differ: %+v / %+v", direct.Error, proxy.Error)
			}
		})
	}
}
