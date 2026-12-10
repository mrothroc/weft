package daemoncontract_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func readTaskEscalations(t *testing.T, h *servertest.WorkerHarness, id string) []escalation.Escalation {
	t.Helper()
	args := map[string]any{"action": "list_escalations", "task_id": id}
	direct := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tasks", "list_escalations", args))
	proxy := servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tools", "handle", map[string]any{"tool": "tasks", "arguments": args}))
	if !bytes.Equal(direct, proxy) {
		t.Fatalf("route mismatch: %s / %s", direct, proxy)
	}
	var got struct {
		Data []escalation.Escalation `json:"data"`
	}
	if err := json.Unmarshal(direct, &got); err != nil {
		t.Fatal(err)
	}
	if got.Data == nil {
		t.Fatalf("null data: %s", direct)
	}
	return got.Data
}

func TestTaskEscalationsRealWorker(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		name := "unscoped-row"
		if scoped {
			name = "scoped-row"
		}
		t.Run(name, func(t *testing.T) { testTaskEscalationsRealWorker(t, scoped) })
	}
}

func testTaskEscalationsRealWorker(t *testing.T, scoped bool) {
	for _, cross := range []bool{false, true} {
		name := "same-root"
		if cross {
			name = "registered-root"
		}
		t.Run(name, func(t *testing.T) {
			h := servertest.NewWorkerHarness(t)
			id := h.SeedTask(json.RawMessage(`{"prompt":"escalate"}`), executor.TaskContract{}, "codex", nil)
			if len(readTaskEscalations(t, h, id)) != 0 {
				t.Fatal("cold escalation")
			}
			cold := filepath.Join(h.Root, ".weft", "daemon.db")
			for _, path := range []string{cold, cold + "-wal", cold + "-shm"} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("read created %s: %v", path, err)
				}
			}
			root := h.Root
			if cross {
				root = t.TempDir()
			}
			rowRoot := ""
			if scoped {
				rowRoot = root
				if _, err := h.Store.DB().Exec(`UPDATE task_queue SET project_root=? WHERE task_id=?`, root, id); err != nil {
					t.Fatal(err)
				}
			}
			var storedRoot string
			if err := h.Store.DB().QueryRow(`SELECT project_root FROM task_queue WHERE task_id=?`, id).Scan(&storedRoot); err != nil || storedRoot != rowRoot {
				t.Fatalf("escalation stored root=%q, want %q: %v", storedRoot, rowRoot, err)
			}
			servertest.MustResultBytes(t, h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{WorkerID: servertest.WorkerID, Engines: []string{"codex"}, MaxParallel: 1, Labels: map[string]string{coreworker.ProjectRootLabel: root}}}))
			var lease hostPluginWorkerLease
			if err := json.Unmarshal(servertest.MustResultBytes(t, h.Call("worker_lease", coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: daemonproto.RunContractVersion})), &lease); err != nil {
				t.Fatal(err)
			}
			servertest.MustResultBytes(t, h.Call("worker_ack", hostLeaseTokenParams{LeaseToken: lease.LeaseToken}))
			servertest.MustResultBytes(t, h.Call("worker_escalate", hostEscalateParams{LeaseToken: lease.LeaseToken, Event: executor.EscalationEvent{Reason: executor.EscalationReasonHumanReviewRequest, Question: "Inspect manually", Options: []string{"proceed"}, Metadata: map[string]string{"probe": "real-worker"}}}))
			daemon := escalation.NewLazyStore(filepath.Join(root, ".weft", "daemon.db"))
			t.Cleanup(func() { _ = daemon.Close() })
			rows, err := daemon.ListPendingEscalations(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("writer premise: %+v / %v", rows, err)
			}
			esc := rows[0]
			var beforeTask, beforeQueue string
			if err = h.Store.DB().QueryRow(`SELECT status FROM tasks WHERE id=?`, id).Scan(&beforeTask); err != nil {
				t.Fatal(err)
			}
			if err = h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, id).Scan(&beforeQueue); err != nil {
				t.Fatal(err)
			}
			var reader *weftlocal.Plugin
			if cross {
				if len(readTaskEscalations(t, h, id)) != 0 {
					t.Fatal("boot root leaked registered root")
				}
				failed := doRequest(t, h.Writer, h.Reader, "tasks", "resolve_escalation", map[string]any{"escalation_id": esc.ID, "answer": "Proceed after manual inspection"})
				if failed.Error == nil || failed.Error.Code != "NOT_FOUND" {
					t.Fatalf("wrong-root resolve: %+v", failed.Error)
				}
				reader, err = weftlocal.New(filepath.Join(h.Root, "test.db"), weftlocal.WithProjectRoot(root))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = reader.Close() })
			} else {
				got := readTaskEscalations(t, h, id)
				if len(got) != 1 || got[0].ID != esc.ID || got[0].Metadata["probe"] != "real-worker" {
					t.Fatalf("task read: %+v", got)
				}
			}
			args := map[string]any{"action": "resolve_escalation", "escalation_id": esc.ID, "answer": "Proceed after manual inspection"}
			var raw json.RawMessage
			if cross {
				arg, _ := json.Marshal(map[string]any{"action": "list_escalations", "task_id": id})
				body, e := reader.HandleRequest(t.Context(), "tasks", arg)
				if e != nil {
					t.Fatal(e)
				}
				var got struct {
					Data []escalation.Escalation `json:"data"`
				}
				if e = json.Unmarshal(body, &got); e != nil || len(got.Data) != 1 || got.Data[0].ID != esc.ID {
					t.Fatalf("registered-root read: %s / %v", body, e)
				}
				arg, _ = json.Marshal(args)
				raw, err = reader.HandleRequest(t.Context(), "tasks", arg)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				raw = servertest.MustResultBytes(t, doRequest(t, h.Writer, h.Reader, "tools", "handle", map[string]any{"tool": "tasks", "arguments": args}))
			}
			var resolved escalation.Escalation
			if err = json.Unmarshal(raw, &resolved); err != nil {
				t.Fatal(err)
			}
			if resolved.ResolvedAt == nil || resolved.ResolvedBy != "operator" || resolved.ID != esc.ID {
				t.Fatalf("resolve: %s", raw)
			}
			rows, err = daemon.ListPendingEscalations(t.Context())
			if err != nil || len(rows) != 0 {
				t.Fatalf("daemon still pending: %+v / %v", rows, err)
			}
			var afterTask, afterQueue string
			if err = h.Store.DB().QueryRow(`SELECT status FROM tasks WHERE id=?`, id).Scan(&afterTask); err != nil {
				t.Fatal(err)
			}
			if err = h.Store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, id).Scan(&afterQueue); err != nil {
				t.Fatal(err)
			}
			if beforeTask != afterTask || beforeQueue != afterQueue {
				t.Fatal("resolution changed task or queue")
			}
			if len(readTaskEscalations(t, h, id)) != 0 {
				t.Fatal("task list still pending")
			}
			if cross {
				for _, path := range []string{cold, cold + "-wal", cold + "-shm"} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("wrong-root read/resolve created %s: %v", path, err)
					}
				}
			}
		})
	}
}
